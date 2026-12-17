// Package sdp 读取 SDP 的 m-line 清单，并拿 offer 对照 Layout 做结构检查。
// 编解码等其余一切归媒体面管。
// Package sdp reads the m-line inventory of an SDP and lints an offer
// against a Layout. Codecs and everything else belong to the media plane.
package sdp

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// Media 是解析出的一条 m= section：入会事务需要的仅有的几条 SDP 事实。Mid
// 取自 a=mid:，Direction 取自该 section 的方向属性（属性缺省时按 SDP 默认值
// sendrecv 处理）。
// Media is one parsed m= section: the only SDP facts the join transaction
// needs. Mid comes from a=mid:, Direction from the section's direction
// attribute (the SDP default is sendrecv when the attribute is absent).
type Media struct {
	Mid       string
	Kind      string
	Direction string
}

// directionSendrecv 是无方向属性 m= section 的 SDP 默认方向。Layout 只用
// sendonly/recvonly，所以这种 section 永远对不上，按方向错误拒绝。
// directionSendrecv is the SDP default direction of an m= section with no
// direction attribute. The Layout only ever uses sendonly/recvonly, so such a
// section never matches and is rejected as a direction error.
const directionSendrecv = "sendrecv"

// kindApplication 是浏览器为 data channel 自行加的那条 m-line。媒体面会协商
// 它，但它不承载 Seat，所以 Lint 容忍它。
// kindApplication is the m-line a browser adds for a data channel. The media
// plane negotiates it, but it carries no Seat, so Lint tolerates it.
const kindApplication = "application"

// Parse 抽出 SDP 的 m-line 清单：每条 m= section 一项，按出现顺序排列。只读
// m= 行的 kind、a=mid: 标签和方向属性。
// Parse extracts the m-line inventory of an SDP: one entry per m= section, in
// order. Only the m= line's kind, the a=mid: label and the direction
// attribute are read.
func Parse(sdp string) []Media {
	var medias []Media
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "m=") {
			kind := ""
			if fields := strings.Fields(strings.TrimPrefix(line, "m=")); len(fields) > 0 {
				kind = fields[0]
			}
			medias = append(medias, Media{Kind: kind, Direction: directionSendrecv})
			continue
		}
		if len(medias) == 0 {
			// 第一条 m= 之前的行都是会话级属性。
			// Lines before the first m= are session-level attributes.
			continue
		}
		current := &medias[len(medias)-1]
		if mid, ok := strings.CutPrefix(line, "a=mid:"); ok {
			current.Mid = strings.TrimSpace(mid)
			continue
		}
		switch line {
		case "a=sendonly", "a=recvonly", "a=sendrecv", "a=inactive":
			current.Direction = strings.TrimPrefix(line, "a=")
		}
	}
	return medias
}

// LintError 是被拒绝的 offer，带着线上错误码：m-line 数量或 mid 集合不对是
// BAD_LAYOUT，单条 m-line 方向不对是 BAD_DIRECTION。
// LintError is a rejected offer carrying its wire error code: BAD_LAYOUT for a
// wrong m-line count or mid set, BAD_DIRECTION for a wrong per-m-line
// direction.
type LintError struct {
	Code   string
	Reason string
}

func (e *LintError) Error() string { return e.Code + ": " + e.Reason }

// Lint 在调用媒体面之前先拿 offer 的结构对照 Layout：音频/视频的 m-line 数
// 必须与 Layout 相同，mid 集合必须与 Layout 的 mids 完全一致，每条的方向也
// 必须与 Layout 相同。
//
// `application` 的 m-line 最多容忍一条。页面开 data channel 时浏览器自己会加
// 这条，它在 m-line 顺序里的位置不可预测，所以只检查它的 mid 是否与 Layout
// 的 mids 冲突。方向不做检查：浏览器可能写 sendrecv、inactive 或干脆不写，
// 这些都说明不了任何 Seat 的事。
// Lint compares the offer's structure against the Layout before any
// media-plane call is made. The audio/video m-line count must equal the
// Layout's, their mid set must match the Layout's mids as an exact set, and
// each one's direction must match the Layout's.
//
// An `application` m-line is tolerated, at most one. A browser adds it itself
// when the page opens a data channel, and its position in the m-line order is
// not predictable, so its mid is checked only for collision with the Layout's
// mids. Its direction is not checked: the browser may write sendrecv, inactive,
// or omit the attribute, and none of those say anything about a Seat.
func Lint(offerSDP string, l layout.Layout) *LintError {
	medias := Parse(offerSDP)

	// 先把 application section 拆出去再比较数量，函数其余部分的严格程度保持
	// 原样。
	// Split the application sections out before the counts are compared, so the
	// rest of this function stays exactly as strict as it was.
	var media, application []Media
	for _, m := range medias {
		if m.Kind == kindApplication {
			application = append(application, m)
			continue
		}
		media = append(media, m)
	}
	if len(application) > 1 {
		return &LintError{
			Code:   protocol.ErrCodeBadLayout,
			Reason: fmt.Sprintf("offer has %d application m-lines, at most 1 is allowed", len(application)),
		}
	}

	if len(media) != len(l.Mids) {
		return &LintError{
			Code:   protocol.ErrCodeBadLayout,
			Reason: fmt.Sprintf("offer has %d m-lines, the layout expects %d", len(media), len(l.Mids)),
		}
	}

	byMid := make(map[string]Media, len(media))
	for _, m := range media {
		byMid[m.Mid] = m
	}
	// 数量相等且每个 Layout mid 都在，就证明了 mid 集合精确匹配：某个 mid 重复
	// 必然顶掉另一个的位置。
	// Equal counts plus every Layout mid present proves the mid set matches
	// exactly: a duplicated mid would leave another one missing.
	for _, want := range l.Mids {
		if _, ok := byMid[want.Mid]; !ok {
			return &LintError{
				Code:   protocol.ErrCodeBadLayout,
				Reason: fmt.Sprintf("offer mid set differs from the layout: mid %s missing", want.Mid),
			}
		}
	}
	// application m-line 的 mid 可以随便取，只要不抢 Layout 已有的：撞上会让
	// 一个 Seat 失去可寻址的 mid。
	// The application m-line may carry any mid as long as it does not steal one
	// the Layout owns: a collision would make a Seat unaddressable.
	for _, a := range application {
		if _, taken := byMid[a.Mid]; taken {
			return &LintError{
				Code:   protocol.ErrCodeBadLayout,
				Reason: fmt.Sprintf("application m-line reuses the layout's mid %s", a.Mid),
			}
		}
	}
	for _, want := range l.Mids {
		got := byMid[want.Mid]
		if got.Direction != want.Direction {
			return &LintError{
				Code:   protocol.ErrCodeBadDirection,
				Reason: fmt.Sprintf("mid %s has direction %q, the layout wants %q", want.Mid, got.Direction, want.Direction),
			}
		}
	}
	return nil
}

// LintShare 在共享连接的 offer 进入媒体面之前检查它的形状：恰好一条视频
// sendonly，零条或一条音频 sendonly，最多一条 application，非 application
// 的 mid 按出现顺序从 0 连续。形状不对是 BAD_LAYOUT，方向不对是
// BAD_DIRECTION。共享连接与会议 Layout 无关，所以这里只检查这一种固定形状。
// LintShare checks a share-connection offer's shape before it reaches the
// media plane: exactly one sendonly video, zero or one sendonly audio, at
// most one application, and non-application mids contiguous from 0 in order
// of appearance. A wrong shape is BAD_LAYOUT and a wrong direction is
// BAD_DIRECTION. A share connection is unrelated to the meeting Layout, so
// only this fixed shape is checked here.
func LintShare(offerSDP string) *LintError {
	medias := Parse(offerSDP)
	application := make([]Media, 0, 1)
	media := make([]Media, 0, len(medias))
	for _, m := range medias {
		if m.Kind == kindApplication {
			application = append(application, m)
			continue
		}
		media = append(media, m)
	}
	if len(application) > 1 {
		return &LintError{
			Code:   protocol.ErrCodeBadLayout,
			Reason: fmt.Sprintf("share offer has %d application m-lines, at most 1 is allowed", len(application)),
		}
	}
	video, audio := 0, 0
	for _, m := range media {
		switch m.Kind {
		case "video":
			video++
		case "audio":
			audio++
		default:
			return &LintError{
				Code:   protocol.ErrCodeBadLayout,
				Reason: fmt.Sprintf("share offer has an unexpected %q m-line", m.Kind),
			}
		}
	}
	if video != 1 || audio > 1 {
		return &LintError{
			Code:   protocol.ErrCodeBadLayout,
			Reason: fmt.Sprintf("share offer has %d video and %d audio m-lines, want 1 video and 0 or 1 audio", video, audio),
		}
	}
	for i, m := range media {
		want := strconv.Itoa(i)
		if m.Mid != want {
			return &LintError{
				Code:   protocol.ErrCodeBadLayout,
				Reason: fmt.Sprintf("share offer mid at section %d is %q, want %q (contiguous from 0)", i, m.Mid, want),
			}
		}
	}
	for _, a := range application {
		for _, m := range media {
			if a.Mid == m.Mid {
				return &LintError{
					Code:   protocol.ErrCodeBadLayout,
					Reason: fmt.Sprintf("share offer application m-line reuses mid %s", a.Mid),
				}
			}
		}
	}
	for _, m := range media {
		if m.Direction != layout.DirectionSendonly {
			return &LintError{
				Code:   protocol.ErrCodeBadDirection,
				Reason: fmt.Sprintf("share offer mid %s has direction %q, want %q", m.Mid, m.Direction, layout.DirectionSendonly),
			}
		}
	}
	return nil
}
