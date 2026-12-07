package expr

import (
	"strings"
	"sync"
	"testing"

	"github.com/dshills/faultline/internal/ir"
)

var (
	exampleOnce sync.Once
	exampleTwin *ir.Twin
	exampleErr  error
)

// example loads the §6.2–6.10 example IR. Action indexes: 0 Pay (server,
// param id, returns enum{ok, rejected}), 1 SendRequest (client, param id),
// 2 RetryRequest (client), 3 HandleReply (client, receive replies as id),
// 4 HandleRequest (server, receive requests as m).
func example(t testing.TB) *ir.Twin {
	t.Helper()
	exampleOnce.Do(func() { exampleTwin, exampleErr = ir.Load("testdata/orderservice.twin.yaml") })
	if exampleErr != nil {
		t.Fatal(exampleErr)
	}
	return exampleTwin
}

const (
	actPay = iota
	actSendRequest
	actRetry
	actHandleReply
	actHandleRequest
	invariant = -1
)

func diagIDs(ds []Diagnostic) string {
	var b strings.Builder
	for _, d := range ds {
		b.WriteString(d.String())
		b.WriteByte('\n')
	}
	return b.String()
}

func hasID(ds []Diagnostic, id string) bool {
	for _, d := range ds {
		if d.ID == id {
			return true
		}
	}
	return false
}
