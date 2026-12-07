package expr

import "math/big"

// checkReturns enforces V-TYPE-6 on an action effect: with a returns type,
// every path that does not end in fail(...) executes return exactly once
// (return ends execution, so "once" means "at least once and nothing runs
// after it"); statements after a return or fail are unreachable and are
// reported as well.
func (c *checker) checkReturns(b *Block) {
	ends := c.terminates(b)
	if c.action != nil && c.action.Returns != nil && !ends {
		c.report(b.P, TypeReturn, "action %s declares returns but some path through its effect does not execute return", c.action.Name)
	}
}

// terminates reports whether every path through b ends in return or fail,
// reporting unreachable statements.
func (c *checker) terminates(b *Block) bool {
	for i, s := range b.Stmts {
		if c.stmtTerminates(s) {
			if i+1 < len(b.Stmts) {
				c.report(b.Stmts[i+1].Position(), TypeReturn, "statement is unreachable: it follows a return or fail")
			}
			return true
		}
	}
	return false
}

func (c *checker) stmtTerminates(s Stmt) bool {
	switch x := s.(type) {
	case *Return, *Fail:
		return true
	case *Block:
		return c.terminates(x)
	case *If:
		t := c.terminates(x.Then)
		if x.Else == nil {
			return false
		}
		return c.stmtTerminates(x.Else) && t
	case *Choose:
		return c.terminates(x.Body)
	case *For:
		c.terminates(x.Body) // report unreachable code inside
		return false
	}
	return false
}

// saturation cap for counts computed below.
const countCap = int64(1) << 40

func satMul(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a > countCap/b {
		return countCap
	}
	return a * b
}

func satAdd(a, b int64) int64 {
	if a > countCap-b {
		return countCap
	}
	return a + b
}

// MaxDurableWrites returns the maximum number of durable writes (§6.8.3) on
// any path through b, counting a loop body once per domain value (the
// loop's MaxSize). The result saturates at 2^40.
func MaxDurableWrites(b *Block) int64 {
	if b == nil {
		return 0
	}
	var n int64
	for _, s := range b.Stmts {
		n = satAdd(n, stmtDurable(s))
	}
	return n
}

func stmtDurable(s Stmt) int64 {
	switch x := s.(type) {
	case *Assign:
		if x.Target.Durable {
			return 1
		}
	case *Mutate:
		if x.Target.Durable {
			return 1
		}
	case *Block:
		return MaxDurableWrites(x)
	case *If:
		t := MaxDurableWrites(x.Then)
		var e int64
		if x.Else != nil {
			e = stmtDurable(x.Else)
		}
		return max(t, e)
	case *For:
		return satMul(MaxDurableWrites(x.Body), x.Domain.MaxSize)
	case *Choose:
		return MaxDurableWrites(x.Body)
	}
	return 0
}

// ChooseBound returns an upper bound on the number of distinct choose
// binding vectors of b (§7.2 V-TYPE-9): the product of the domain sizes of
// every choose on any path, with a choose inside a for loop counted once
// per iteration. An empty domain counts as 1 (it removes events). The
// result saturates at 2^40.
func ChooseBound(b *Block) *big.Int {
	return big.NewInt(chooseBlock(b))
}

func chooseBlock(b *Block) int64 {
	n := int64(1)
	if b == nil {
		return n
	}
	for _, s := range b.Stmts {
		n = satMul(n, chooseStmt(s))
	}
	return n
}

func chooseStmt(s Stmt) int64 {
	switch x := s.(type) {
	case *Block:
		return chooseBlock(x)
	case *If:
		n := chooseBlock(x.Then)
		if x.Else != nil {
			n = max(n, chooseStmt(x.Else)) // only one branch runs
		}
		return n
	case *For:
		per := chooseBlock(x.Body)
		n := int64(1)
		for i := int64(0); i < x.Domain.MaxSize && per > 1; i++ {
			n = satMul(n, per)
			if n == countCap {
				break
			}
		}
		return n
	case *Choose:
		return satMul(max(x.Domain.MaxSize, 1), chooseBlock(x.Body))
	}
	return 1
}
