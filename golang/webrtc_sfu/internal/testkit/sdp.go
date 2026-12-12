package testkit

import (
	"fmt"
	"strings"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
)

// Section 是手工构造的一条 m= section。构造方式照集成脚本的 make_mline
// （tests/integration/test_webrtc_sfu.py）：一行 m=，随后 a=mid 与方向属性。
// Section is one hand-built m= section. The construction mirrors the
// integration scripts' make_mline (tests/integration/test_webrtc_sfu.py):
// an m= line, then a=mid and the direction attribute.
type Section struct {
	// 取值 "audio" | "video" | "application"。
	// "audio" | "video" | "application".
	Kind string
	Mid  string
	// 为空表示这条 section 不带方向属性。
	// empty means the section carries no direction attribute.
	Direction string
}

// KindApplication 是浏览器为 data channel 加的那条 m-line 的类型。
// KindApplication is the m-line kind a browser adds for a data channel.
const KindApplication = "application"

// MakeSDP 把手工构造的 m= section 组装成一份 SDP。
// MakeSDP assembles an SDP from hand-built m= sections.
func MakeSDP(sections []Section) string {
	var b strings.Builder
	b.WriteString("v=0\r\n")
	b.WriteString("o=- 0 0 IN IP4 127.0.0.1\r\n")
	b.WriteString("s=-\r\n")
	b.WriteString("t=0 0\r\n")
	b.WriteString("a=msid-semantic: WMS\r\n")
	for _, s := range sections {
		fmt.Fprintf(&b, "m=%s 9 UDP/TLS/RTP/SAVPF 111 103 9\r\n", s.Kind)
		b.WriteString("c=IN IP4 0.0.0.0\r\na=rtcp-mux\r\n")
		if s.Mid != "" {
			fmt.Fprintf(&b, "a=mid:%s\r\n", s.Mid)
		}
		if s.Direction != "" {
			fmt.Fprintf(&b, "a=%s\r\n", s.Direction)
		}
	}
	return b.String()
}

// OfferFor 把 Layout 逐条 section 照抄成一份 offer：守规矩的客户端从
// join_accept 的 Layout 就能建出这样一份。
// OfferFor mirrors a Layout section for section: the offer a conforming
// client builds from its join_accept Layout.
func OfferFor(l layout.Layout) string {
	sections := make([]Section, 0, len(l.Mids))
	for _, m := range l.Mids {
		sections = append(sections, Section{Kind: m.Type, Mid: m.Mid, Direction: m.Direction})
	}
	return MakeSDP(sections)
}

// OfferForWithDataChannel 照抄 Layout，再追加页面打开 data channel 后浏览器
// 自己会加的那条 application m-line。mid 不得撞上任何 Layout mid，调用方传
// Layout 最后一个的后一个数。
// OfferForWithDataChannel mirrors a Layout and appends the application m-line a
// browser adds itself once the page opens a data channel. mid must not collide
// with any Layout mid; callers pass one past the Layout's last.
func OfferForWithDataChannel(l layout.Layout, mid string) string {
	sections := SectionsOf(OfferFor(l))
	sections = append(sections, Section{Kind: KindApplication, Mid: mid, Direction: "sendrecv"})
	return MakeSDP(sections)
}

// AnswerForWithDataChannel 是 AnswerFor 再加上同一条 application m-line，
// 真 answer 就是这样照抄 offer 的 data-channel section 的。
// AnswerForWithDataChannel is AnswerFor plus the same application m-line, the
// way a real answer mirrors the offer's data-channel section.
func AnswerForWithDataChannel(l layout.Layout, mid string) string {
	sections := SectionsOf(AnswerFor(l))
	sections = append(sections, Section{Kind: KindApplication, Mid: mid, Direction: "sendrecv"})
	return MakeSDP(sections)
}

// AnswerFor 构造假媒体面要回的那份 answer SDP：把 Layout 的每条 m-line 方向
// 翻转后照抄，真 answer 照抄 offer 时就是这个做法。
// AnswerFor builds the answer SDP the fake media plane returns: the Layout's
// m-lines mirrored with the directions flipped, the way a real answer mirrors
// an offer.
func AnswerFor(l layout.Layout) string {
	sections := make([]Section, 0, len(l.Mids))
	for _, m := range l.Mids {
		dir := layout.DirectionRecvonly
		if m.Direction == layout.DirectionRecvonly {
			dir = layout.DirectionSendonly
		}
		sections = append(sections, Section{Kind: m.Type, Mid: m.Mid, Direction: dir})
	}
	return MakeSDP(sections)
}

// DropLast 去掉最后一条 section，即「少一条 m-line」的变形。
// DropLast removes the final section, the "one m-line short" mutation.
func DropLast(sections []Section) []Section {
	return sections[:len(sections)-1]
}

// SectionsOf 把 MakeSDP 产出的 SDP 还原回 section 列表，用例可以改完再交回
// 去。它照 Parse 的规则：不带方向属性的 section 按 sendrecv 上报。
// SectionsOf rebuilds the section list of an SDP built by MakeSDP, so a case
// can mutate it before handing it back. It mirrors Parse's rules: a section
// with no direction attribute is reported as sendrecv.
func SectionsOf(sdp string) []Section {
	var out []Section
	current := -1
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimRight(line, "\r")
		if rest, ok := strings.CutPrefix(line, "m="); ok {
			kind := ""
			if fields := strings.Fields(rest); len(fields) > 0 {
				kind = fields[0]
			}
			out = append(out, Section{Kind: kind, Direction: directionSendrecv})
			current = len(out) - 1
			continue
		}
		if current < 0 {
			continue
		}
		if mid, ok := strings.CutPrefix(line, "a=mid:"); ok {
			out[current].Mid = strings.TrimSpace(mid)
			continue
		}
		switch line {
		case "a=sendonly", "a=recvonly", "a=sendrecv", "a=inactive":
			out[current].Direction = strings.TrimPrefix(line, "a=")
		}
	}
	// 方向属性缺省就是 SDP 的默认值；这里改回报为空，让「去掉属性」的变形
	// 还原出与原文一致的文本。
	// An absent direction attribute is the SDP default; report it as empty so
	// a mutation that omits the attribute reproduces the original text.
	for i := range out {
		if out[i].Direction == directionSendrecv {
			out[i].Direction = ""
		}
	}
	return out
}

// directionSendrecv 是不带方向属性的 m= section 在 SDP 里的默认方向。
// directionSendrecv is the SDP default direction of an m= section with no
// direction attribute.
const directionSendrecv = "sendrecv"
