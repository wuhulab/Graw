package graw

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPasswdHomeForUID(t *testing.T) {
	p := filepath.Join(t.TempDir(), "passwd")
	content := "# comment\nroot:x:0:0:root:/root:/bin/sh\nuser:x:1000:1000:User:/home/user:/bin/bash\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := passwdHomeForUID(p, 0); got != "/root" {
		t.Fatalf("uid 0 home = %q, want /root", got)
	}
	if got := passwdHomeForUID(p, 1000); got != "/home/user" {
		t.Fatalf("uid 1000 home = %q, want /home/user", got)
	}
	if got := passwdHomeForUID(p, 2000); got != "" {
		t.Fatalf("未知 uid 应返回空串，实际 %q", got)
	}
}
