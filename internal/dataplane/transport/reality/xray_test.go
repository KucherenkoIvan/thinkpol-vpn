package reality

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestStockXray is the two-handshake check against stock Xray, from the
// lab's image: the dialer's seal verifies with the right short id, and a
// wrong one is spliced to the target, raw and whole, whose real
// certificate fails the dial.
func TestStockXray(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	const server = "127.0.0.1:44443"
	k := newKeys(t)
	id, _ := shortIDs()
	tg := newTargetAt(t, "127.0.0.1:0")
	conf, err := json.Marshal(map[string]any{
		"log": map[string]any{"loglevel": "warning"},
		"inbounds": []any{map[string]any{
			"listen": "127.0.0.1", "port": 44443, "protocol": "trojan",
			"settings": map[string]any{"clients": []any{map[string]any{"password": "unused"}}},
			"streamSettings": map[string]any{
				"network": "raw", "security": "reality",
				"realitySettings": map[string]any{
					"target":      tg.ln.Addr().String(),
					"serverNames": []string{serverName},
					"privateKey":  base64.RawURLEncoding.EncodeToString(k.private),
					"shortIds":    []string{hex.EncodeToString(id)},
					"maxTimeDiff": (5 * time.Minute).Milliseconds(),
				},
			},
		}},
		"outbounds": []any{map[string]any{"protocol": "blackhole"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, conf, 0o600); err != nil {
		t.Fatal(err)
	}
	xray := exec.CommandContext(t.Context(), "xray", "run", "-c", path)
	stdout, err := xray.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := xray.Start(); err != nil {
		t.Fatal(err)
	}
	// It says so once it listens, then its log is read out.
	log := bufio.NewScanner(stdout)
	started := false
	for !started && log.Scan() {
		started = strings.Contains(log.Text(), " started")
		t.Log(log.Text())
	}
	if !started {
		t.Fatal("Xray didn't start")
	}
	go func() { _, _ = io.Copy(io.Discard, stdout) }()
	tr := newTransport(Options{})

	t.Run("right short id", func(t *testing.T) {
		if _, err := dial(t, tr, server, k, id); err != nil {
			t.Fatalf("Xray didn't prove its key: %v", err)
		}
	})
	t.Run("wrong short id", func(t *testing.T) {
		wrong, _ := shortIDs()
		tp := newTap(t, server)
		if _, err := dial(t, tr, tp.addr(), k, wrong); !errors.Is(err, ErrNotAuthenticated) {
			t.Fatalf("dial with a wrong short id: %v, want %v", err, ErrNotAuthenticated)
		}
		if !splicedWhole(tg, tp) {
			t.Error("the target didn't receive exactly what the dialer sent")
		}
	})
}
