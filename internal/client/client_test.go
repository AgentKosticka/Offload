package client

import (
	"os"
	"strings"
	"testing"
)

func TestSSH(t *testing.T) {
	for _, s := range []string{"-oProxyCommand=echo", "ssh://user:pass@bad", "vps;other", "https://host/foo"} {
		if _, e := ssh(s, ""); e == nil {
			t.Fatal(s)
		}
	}
	cmd, e := ssh("ssh://demo@vps:22222", "constant")
	if e != nil || !strings.HasSuffix(strings.Join(cmd.Args, " "), "-p 22222 demo@vps constant") {
		t.Fatal(cmd, e)
	}
}
func TestConfig(t *testing.T) {
	t.Setenv("OFFLOAD_HOME", t.TempDir())
	if _, e := Main([]string{"server", "add", "example", "ssh://user@localhost"}); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(os.Getenv("OFFLOAD_HOME") + "/config.json"); e != nil {
		t.Fatal(e)
	}
	if _, e := Main([]string{"--local", "build"}); e == nil {
		t.Fatal("implicit local execution")
	}
	code, e := Main([]string{"--local", "--", "sh", "-c", "exit 42"})
	if e != nil || code != 42 {
		t.Fatal(code, e)
	}
}
