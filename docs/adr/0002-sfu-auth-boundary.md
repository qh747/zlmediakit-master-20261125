# SFU 会议上限校验放在信令服务，安全边界是网络层与 API hook

会议人数上限是业务策略，只在 Go 信令服务校验，ZLMediaKit 侧不重复校验 m-line 数或人数；`/index/api/webrtc` 系列接口不带 `CHECK_SECRET`，与既有接口一致。真正的边界是部署时 HTTP 端口不对公网开放；日后加固的正确路径是给 webrtc 相关 API 加 hook 鉴权，而不是在媒体面加业务校验。

考虑过的替代是在 ZLMediaKit 侧校验 m-line 数：需要在 C++ 里重复实现一遍上限判断，与「配置都在 Go」的决定冲突，且绕过信令直连的调用者本来就能伪造一份合法 offer，拦不住真正的攻击面。
