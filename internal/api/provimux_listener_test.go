package api

import (
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

// Provimux: one line at start when the API listens on every interface, saying how to keep it to this machine.
func TestProvimuxLogListenerScope(t *testing.T) {
	hook := logtest.NewGlobal()
	defer hook.Reset()
	for host, want := range map[string]bool{"": true, "0.0.0.0": true, "::": true, "127.0.0.1": false, "localhost": false, "192.168.1.20": false} {
		hook.Reset()
		provimuxLogListenerScope(&config.Config{Host: host, Port: 18517})
		lines := hook.AllEntries()
		if !want {
			if len(lines) != 0 {
				t.Errorf("host %q: logged %q", host, lines[0].Message)
			}
			continue
		}
		if len(lines) != 1 || !strings.Contains(lines[0].Message, "listening on every interface, port 18517") ||
			!strings.Contains(lines[0].Message, `server.host: "127.0.0.1"`) {
			t.Errorf("host %q: logged %v, want the one line", host, lines)
		}
	}
}
