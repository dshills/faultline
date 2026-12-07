// A sample project for `faultline conform`: a small Go implementation of
// the order_lifecycle reference model with a subprocess adapter
// (cmd/adapter) and a Go adapter test (impl/conform_test.go). It is a
// separate module so the faultline module's ./... never builds it; tests
// copy it into a temporary directory and point the replace directive at
// the repository root.
module example.com/orderlifecycle

go 1.23

require github.com/dshills/faultline v0.0.0

replace github.com/dshills/faultline => ../../..
