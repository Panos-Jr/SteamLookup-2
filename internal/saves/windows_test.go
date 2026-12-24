//go:build windows

package saves

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestWindowsParts(t *testing.T) {
	c, err := protect([]byte("secret"))
	if err != nil || bytes.Contains(c, []byte("secret")) {
		t.Fatal("not encrypted", err)
	}
	if p, err := unprotect(c); err != nil || string(p) != "secret" {
		t.Fatal(string(p), err)
	}
	self, _ := os.Executable()
	l, err := processes()
	found := false
	for _, p := range l {
		found = found || strings.EqualFold(p, self)
	}
	if err != nil || !found {
		t.Fatal("own process not listed", self, l, err)
	}
	r := SystemRoots(`C:\Steam`, `C:\Steam\g`)
	for _, k := range []string{"userprofile", "appdata", "localappdata", "documents"} {
		if len(r[k]) == 0 {
			t.Error("no folder for", k)
		}
	}
	if err := SetStartup(true); err != nil {
		t.Error(err)
	}
	if err := SetStartup(false); err != nil {
		t.Error(err)
	}
}
