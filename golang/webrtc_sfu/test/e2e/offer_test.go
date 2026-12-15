package e2e

import (
	"fmt"
	"strings"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
)

// e2eOffer 按给定 Layout 构造一份真的 SDP offer：覆盖全部 mid 的 BUNDLE 组、
// 每个 Layout mid 一条 m= 行，外加媒体面 SDP 解析器要求的会话级属性（ICE
// 凭据、DTLS 指纹、rtcp-mux，以及随附配置偏好的编解码的 rtpmap）。
//
// 单测的 offerFor 刻意极简——只需过本服务的结构检查。真媒体面更严：它的
// webrtc/Sdp.cpp 会校验 BUNDLE 组，并要求可用的 ICE/DTLS 候选才能应答，端
// 到端套件因此不能复用那个极简构造器。
// e2eOffer builds a real SDP offer for the given Layout: a BUNDLE group
// covering every mid, one m= line per Layout mid, and the session-level
// attributes the media plane's SDP parser demands (ICE credentials, DTLS
// fingerprint, rtcp-mux, rtpmap for the codecs the shipped config prefers).
//
// The unit tests' offerFor is deliberately minimal — it only has to survive
// this service's structural lint. A real media plane is stricter: its
// webrtc/Sdp.cpp checks the BUNDLE group and needs usable ICE/DTLS
// candidates to answer, so the end-to-end suite cannot reuse the minimal
// builder.
func e2eOffer(l layout.Layout) string {
	mids := make([]string, 0, len(l.Mids))
	for _, m := range l.Mids {
		mids = append(mids, m.Mid)
	}

	var b strings.Builder
	b.WriteString("v=0\r\n")
	b.WriteString("o=- 4611731400430051336 2 IN IP4 127.0.0.1\r\n")
	b.WriteString("s=-\r\n")
	b.WriteString("t=0 0\r\n")
	fmt.Fprintf(&b, "a=group:BUNDLE %s\r\n", strings.Join(mids, " "))
	b.WriteString("a=msid-semantic: WMS\r\n")
	// 浏览器的 offer 里 ICE 与 DTLS 是会话级属性，因为每条 m-line 都在同一个
	// BUNDLE 组里。
	// ICE and DTLS are session-level in a browser's offer because every
	// m-line is in the same BUNDLE group.
	b.WriteString("a=ice-ufrag:e2eUFrag\r\n")
	b.WriteString("a=ice-pwd:e2ePassword0123456789abcdef\r\n")
	b.WriteString("a=ice-options:trickle\r\n")
	b.WriteString("a=fingerprint:sha-256 " + e2eFingerprint + "\r\n")
	b.WriteString("a=setup:actpass\r\n")

	for _, m := range l.Mids {
		switch m.Type {
		case layout.TypeAudio:
			fmt.Fprintf(&b, "m=audio 9 UDP/TLS/RTP/SAVPF 111 0 8\r\n")
			b.WriteString("a=rtpmap:111 opus/48000/2\r\n")
			b.WriteString("a=rtpmap:0 PCMU/8000\r\n")
			b.WriteString("a=rtpmap:8 PCMA/8000\r\n")
		default:
			fmt.Fprintf(&b, "m=video 9 UDP/TLS/RTP/SAVPF 96 97\r\n")
			b.WriteString("a=rtpmap:96 H264/90000\r\n")
			b.WriteString("a=fmtp:96 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f\r\n")
			b.WriteString("a=rtpmap:97 VP8/90000\r\n")
		}
		b.WriteString("c=IN IP4 0.0.0.0\r\n")
		b.WriteString("a=rtcp:9 IN IP4 0.0.0.0\r\n")
		b.WriteString("a=rtcp-mux\r\n")
		b.WriteString("a=rtcp-rsize\r\n")
		fmt.Fprintf(&b, "a=mid:%s\r\n", m.Mid)
		fmt.Fprintf(&b, "a=%s\r\n", m.Direction)
		b.WriteString("a=msid:- stream\r\n")
		if m.Kind == layout.KindUplink {
			b.WriteString("a=ssrc:1001 cname:e2e\r\n")
		}
	}
	return b.String()
}

// e2eFingerprint 是一个语法合法的 sha-256 指纹。媒体面只解析它；DTLS 永远不会
// 握手完成，因为套件不做握手——它断言的是信令与绑定契约，不是媒体流。
// e2eFingerprint is a syntactically valid sha-256 fingerprint. The media plane
// only parses it; DTLS never completes because the suite does not perform a
// handshake — it asserts the signaling and binding contract, not media flow.
const e2eFingerprint = "AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:" +
	"AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99"
