package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestManagedSharePrivateChild(t *testing.T) {
	if os.Getenv("NG_TEST_SHARE_PIPE") == "fixture" {
		var start [1]byte
		if _, err := io.ReadFull(os.Stdin, start[:]); err != nil || start[0] != 'S' {
			os.Exit(2)
		}
		fmt.Println(`{"phase":"awaiting_authorization"}`)
		fmt.Println(`{"authorization":"https://login.tailscale.com/a/test-only"}`)
		fmt.Println(`{"phase":"running","url":"https://fixture.ts.net/v1"}`)
		io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestManagedSharePrivateChild$")
	cmd.Env = append(os.Environ(), "NG_TEST_SHARE_PIPE=fixture")
	g := &gatewayChild{}
	var phases []string
	g.runShare(ctx, cmd, func(f shareFrame) error {
		phases = append(phases, f.Phase)
		if f.Phase == "running" {
			if f.URL != "https://fixture.ts.net/v1" || g.authorization() != "" {
				t.Error("private data escaped")
			}
			cancel()
		}
		return nil
	})
	if strings.Join(phases, ",") != "awaiting_authorization,running" || cmd.ProcessState == nil || !cmd.ProcessState.Success() {
		t.Fatal(phases, cmd.ProcessState)
	}
}

func TestShareStrictEvents(t *testing.T) {
	for _, bad := range []string{`{"authorization":"https://login.tailscale.com/a/bad"}`, `{"phase":"running","url":"https://example.invalid/v1"}`, `{"phase":"running","phase":"running","url":"https://fixture.ts.net/v1"}`, `{"phase":"running","url":"https://fixture.ts.net/v1","secret":"x"}`, `{"phase":"failed"}`} {
		g := &gatewayChild{}
		g.scanPrivate(strings.NewReader(bad+"\n"+`{"phase":"running","url":"https://fixture.ts.net/v1"}`+"\n"), func(f shareFrame) error { t.Error("accepted", bad); return nil })
		if g.authorization() != "" {
			t.Fatal("retained authorization")
		}
	}
}
