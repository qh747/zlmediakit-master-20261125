// Package testkit is test-only support shared by more than one package's
// tests: SDP builders, Layout probes, WebSocket helpers, and an in-process
// fake media plane. It exists as its own package because Go's per-directory
// package boundary means something two test packages both need cannot live in
// either one's _test.go without a cycle.
//
// Nothing here is imported by production code. It depends only on layout and
// protocol, never on a package under test.
package testkit
