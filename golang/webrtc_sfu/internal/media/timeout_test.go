package media_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/media"
)

// 媒体面卡死——接受连接、收下请求、不回包——时，每个调用都要在自己的预算内
// 以可读错误返回，而不是把调用方挂死。预算经 NewClientWithTimeouts 注入成
// 50 毫秒让测试跑得快，生产值 10s/300s 由 TestNewClientEquipsDefaultTimeouts
// 单独钉住。
// A wedged media plane — connection accepted, request recorded, never an
// answer — must turn every call into a readable error within its own budget
// instead of hanging the caller. The budget is injected as 50ms through
// NewClientWithTimeouts to keep the test fast; the production values 10s/300s
// are pinned separately by TestNewClientEquipsDefaultTimeouts.

const stuckBudget = 50 * time.Millisecond

// stuckPlane 起一个装好全局卡死闸门的假媒体面。
// stuckPlane starts a fake media plane with the global wedge armed.
func stuckPlane(t *testing.T) *fakeplane.Plane {
	t.Helper()
	fake := fakeplane.New(t)
	hold := make(chan struct{})
	fake.SetHoldAll(hold)
	t.Cleanup(func() { close(hold) })
	return fake
}

func TestNewClientEquipsDefaultTimeouts(t *testing.T) {
	client := media.NewClient("http://127.0.0.1:1", "test-secret")
	control, download := client.Timeouts()
	if control != 10*time.Second {
		t.Errorf("control budget = %s, want 10s", control)
	}
	if download != 300*time.Second {
		t.Errorf("download budget = %s, want 300s", download)
	}
}

func TestControlCallsTimeOutAgainstStuckPlane(t *testing.T) {
	cases := []struct {
		name string
		op   string
		call func(c *media.Client) error
	}{
		{"negotiate", "negotiate", func(c *media.Client) error {
			_, err := c.Negotiate("room-a", "alice", "v=0\r\n")
			return err
		}},
		{"bind", "bind", func(c *media.Client) error {
			return c.Bind("transport-1", []media.BindSeat{{SeatID: "1", VideoMid: "2", AudioMid: "3"}})
		}},
		{"delete", "delete", func(c *media.Client) error {
			return c.DeleteTransport("transport-1", "token-1")
		}},
		{"startRecord", "startRecord", func(c *media.Client) error {
			return c.StartRecord("room-a", "alice")
		}},
		{"stopRecord", "stopRecord", func(c *media.Client) error {
			return c.StopRecord("room-a", "alice")
		}},
		{"listRecord", "listRecord", func(c *media.Client) error {
			_, err := c.ListMP4("room-a", "alice")
			return err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := stuckPlane(t)
			client := media.NewClientWithTimeouts(fake.URL(), "test-secret", stuckBudget, stuckBudget)

			start := time.Now()
			err := c.call(client)
			if err == nil {
				t.Fatalf("%s succeeded against a stuck media plane", c.name)
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Fatalf("%s took %v, want a fast failure at a %v budget", c.name, elapsed, stuckBudget)
			}
			var me *media.Error
			if !errors.As(err, &me) {
				t.Fatalf("%s error = %T %v, want *media.Error", c.name, err, err)
			}
			if !strings.Contains(err.Error(), c.op) || !strings.Contains(err.Error(), "did not answer within") {
				t.Fatalf("%s error = %q, want %q with a readable no-answer reason", c.name, err, c.op)
			}
			if strings.Contains(err.Error(), "test-secret") {
				t.Fatalf("%s error leaked the secret: %q", c.name, err)
			}
		})
	}
}

func TestDownloadTimesOutAgainstStuckPlane(t *testing.T) {
	fake := stuckPlane(t)
	client := media.NewClientWithTimeouts(fake.URL(), "test-secret", stuckBudget, stuckBudget)

	start := time.Now()
	_, err := client.Download("/data/mp4/room-a/alice/2020-02-01/12-00-00-0.mp4", "")
	if err == nil {
		t.Fatal("download succeeded against a stuck media plane")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("download took %v, want a fast failure at a %v budget", elapsed, stuckBudget)
	}
	var me *media.Error
	if !errors.As(err, &me) {
		t.Fatalf("download error = %T %v, want *media.Error", err, err)
	}
	if !strings.Contains(err.Error(), "download") || !strings.Contains(err.Error(), "did not answer within") {
		t.Fatalf("download error = %q, want a readable no-answer reason", err)
	}
	if strings.Contains(err.Error(), "test-secret") {
		t.Fatalf("download error leaked the secret: %q", err)
	}
}

func TestIceServersReturnsEmptyAgainstStuckPlane(t *testing.T) {
	// 配置读取被卡住不能拖垮入会：ICEServers 回空数组，join 照常成功。
	// A stuck config read must not break the join: ICEServers answers an
	// empty array and the join proceeds.
	fake := stuckPlane(t)
	client := media.NewClientWithTimeouts(fake.URL(), "test-secret", stuckBudget, stuckBudget)

	start := time.Now()
	got := client.ICEServers()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("ICEServers took %v, want a fast return at a %v budget", elapsed, stuckBudget)
	}
	if len(got) != 0 {
		t.Fatalf("ice_servers = %+v, want empty against a stuck plane", got)
	}
	// 请求确实发到了媒体面并被记下，不是没调用就放弃。
	// The request really reached the plane and was recorded; the empty
	// array is a timeout answer, not a skipped call.
	if reqs := fakeplane.Filter(fake.Requests(), "GET", "/index/api/getServerConfig"); len(reqs) != 1 {
		t.Fatalf("getServerConfig calls = %d, want 1: %+v", len(reqs), fake.Requests())
	}
}
