// Package testkit 是多个包的测试共用的测试专用支撑：SDP 构造器、Layout 探
// 针、WebSocket 助手和进程内假媒体面。单独成包是因为 Go 的包边界按目录划
// 分，两个测试包都需要的东西放进任何一方的 _test.go 都会成环。
//
// 生产代码不 import 这里。它只依赖 layout 与 protocol，从不依赖被测的包。
// Package testkit is test-only support shared by more than one package's
// tests: SDP builders, Layout probes, WebSocket helpers, and an in-process
// fake media plane. It exists as its own package because Go's per-directory
// package boundary means something two test packages both need cannot live in
// either one's _test.go without a cycle.
//
// Nothing here is imported by production code. It depends only on layout and
// protocol, never on a package under test.
package testkit
