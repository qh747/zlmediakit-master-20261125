package sdp

import (
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

// 共享连接的 offer 形状：恰好一条视频 sendonly，零或一条音频 sendonly，mid
// 从 0 连续，最多一条 application。形状不对是 BAD_LAYOUT，方向不对是
// BAD_DIRECTION。
// The share connection's offer shape: exactly one sendonly video, zero or one
// sendonly audio, contiguous mids from 0, and at most one application. A wrong
// shape is BAD_LAYOUT and a wrong direction is BAD_DIRECTION.
func TestLintShare(t *testing.T) {
	cases := []struct {
		name     string
		sections []testkit.Section
		wantCode string
	}{
		{
			name: "video only",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
			},
		},
		{
			name: "video then audio",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "audio", Mid: "1", Direction: "sendonly"},
			},
		},
		{
			name: "tolerates one application m-line with its own mid",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "audio", Mid: "1", Direction: "sendonly"},
				{Kind: "application", Mid: "9", Direction: "sendrecv"},
			},
		},
		{
			name:     "no video",
			sections: []testkit.Section{{Kind: "audio", Mid: "0", Direction: "sendonly"}},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name: "two videos",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "video", Mid: "1", Direction: "sendonly"},
			},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name: "two audios",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "audio", Mid: "1", Direction: "sendonly"},
				{Kind: "audio", Mid: "2", Direction: "sendonly"},
			},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name: "three media m-lines",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "audio", Mid: "1", Direction: "sendonly"},
				{Kind: "video", Mid: "2", Direction: "sendonly"},
			},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name:     "unknown media kind",
			sections: []testkit.Section{{Kind: "text", Mid: "0", Direction: "sendonly"}},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name:     "mid does not start at zero",
			sections: []testkit.Section{{Kind: "video", Mid: "1", Direction: "sendonly"}},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name: "mid has a gap",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "audio", Mid: "2", Direction: "sendonly"},
			},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name: "mid order not contiguous",
			sections: []testkit.Section{
				{Kind: "video", Mid: "1", Direction: "sendonly"},
				{Kind: "audio", Mid: "0", Direction: "sendonly"},
			},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name: "duplicate application m-lines",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "application", Mid: "1", Direction: "sendrecv"},
				{Kind: "application", Mid: "2", Direction: "sendrecv"},
			},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name: "application steals a media mid",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "application", Mid: "0", Direction: "sendrecv"},
			},
			wantCode: protocol.ErrCodeBadLayout,
		},
		{
			name:     "video recvonly",
			sections: []testkit.Section{{Kind: "video", Mid: "0", Direction: "recvonly"}},
			wantCode: protocol.ErrCodeBadDirection,
		},
		{
			name: "audio direction wrong",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0", Direction: "sendonly"},
				{Kind: "audio", Mid: "1", Direction: "sendrecv"},
			},
			wantCode: protocol.ErrCodeBadDirection,
		},
		{
			name: "missing direction attribute",
			sections: []testkit.Section{
				{Kind: "video", Mid: "0"},
			},
			wantCode: protocol.ErrCodeBadDirection,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := LintShare(testkit.MakeSDP(c.sections))
			if c.wantCode == "" {
				if err != nil {
					t.Fatalf("LintShare = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("LintShare = nil, want %s", c.wantCode)
			}
			if err.Code != c.wantCode {
				t.Errorf("LintShare code = %s, want %s (reason %q)", err.Code, c.wantCode, err.Reason)
			}
		})
	}
}
