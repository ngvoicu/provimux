package helps

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
)

func TestKeeperPinPooledIdempotentPOSTCannotReplay(t *testing.T) {
	var dials, bodies atomic.Int32
	transport := &http.Transport{
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			client, peer := net.Pipe()
			n := dials.Add(1)
			go func() {
				defer peer.Close()
				reader := bufio.NewReader(peer)
				if n == 1 {
					req, err := http.ReadRequest(reader)
					if err != nil || req.Method != http.MethodGet {
						t.Errorf("warm request: %v, %v", req, err)
						return
					}
					_, _ = fmt.Fprint(peer, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
				}
				req, err := http.ReadRequest(reader)
				if err != nil {
					t.Errorf("POST request: %v", err)
					return
				}
				body, err := io.ReadAll(req.Body)
				_ = req.Body.Close()
				if err != nil || req.Method != http.MethodPost || string(body) != "paid body" || req.Header.Get("Idempotency-Key") != "fixture" {
					t.Errorf("invalid peer POST: %q, %v", body, err)
					return
				}
				bodies.Add(1)
				if n > 1 {
					_, _ = fmt.Fprint(peer, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
				}
				// For the first POST, drop the connection after consuming the body.
			}()
			return client, nil
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	const target = "http://keeper-fixture.invalid/v1/messages"
	warm, err := (&http.Client{Transport: transport}).Get(target)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, warm.Body)
	_ = warm.Body.Close()

	attempt := &keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool { return true }, Released: func() {}}
	guard := &keeperClaudeTransport{next: transport, attempt: attempt, wire: &keeperpin.Wire{}}
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader("paid body"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "fixture")
	resp, err := (&http.Client{Transport: guard}).Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil || dials.Load() != 1 || bodies.Load() != 1 || req.GetBody == nil {
		t.Fatalf("loss err=%v dials=%d bodies=%d attribution reader retained=%v", err, dials.Load(), bodies.Load(), req.GetBody != nil)
	}
}
