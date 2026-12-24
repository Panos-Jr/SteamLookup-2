package local

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGames(t *testing.T) {
	root := t.TempDir()
	main, lib2 := filepath.Join(root, "Steam"), filepath.Join(root, "Lib [2]")
	w := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(s), 0o644)
	}
	w(filepath.Join(main, "steamapps", "libraryfolders.vdf"), "\"libraryfolders\"\n{\n\"0\"\n{\n\t\"path\"\t\t\""+esc(main)+"\"\n}\n\"1\"\n{\n\t\"path\"\t\t\""+esc(lib2)+"\"\n}\n}")
	w(filepath.Join(main, "steamapps", "appmanifest_10.acf"), "\"AppState\"\n{\n\t\"appid\"\t\t\"10\"\n\t\"name\"\t\t\"Zed\"\n\t\"installdir\"\t\t\"Zed\"\n}")
	w(filepath.Join(lib2, "steamapps", "appmanifest_20.acf"), "\"AppState\"\n{\n\t\"appid\"\t\t\"20\"\n\t\"name\"\t\t\"An \\\"Odd\\\" Name\"\n\t\"installdir\"\t\t\"Odd\"\n}")
	w(filepath.Join(main, "steamapps", "appmanifest_30.acf"), "\"AppState\"\n{\n\t\"appid\"\t\t\"30\"\n\t\"name\"\t\t\"Gone\"\n\t\"installdir\"\t\t\"Gone\"\n}")
	w(filepath.Join(main, "steamapps", "common", "Zed", "a"), "")
	w(filepath.Join(lib2, "steamapps", "common", "Odd", "a"), "")
	g := Games(SteamDir(main))
	if len(g) != 2 || g[0].Name != `An "Odd" Name` || g[1].AppID != 10 {
		t.Fatalf("%+v", g)
	}
}

func TestPlaytime(t *testing.T) {
	const v = `"UserLocalConfigStore" { "friends" { "10" { "Playtime" "7" } } "Software" { "Valve" { "Steam" { "apps" { "10" { "LastPlayed" "5" "cloud" { "x" "y" } "Playtime" "125" } "20" { "LastPlayed" "1" } } } } } }`
	if a, b := playtime(v, 10), playtime(v, 20); a != 125 || b != -1 {
		t.Error(a, b)
	}
}

func esc(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }

func TestScan(t *testing.T) {
	d := t.TempDir()
	put := func(n string, b []byte) {
		p := filepath.Join(d, n)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, b, 0o644)
	}
	put("Bin/Game-Win64-Shipping.exe", FakePE(".text", ".bind"))
	put("UnityCrashHandler64.exe", append(FakePE(".text"), make([]byte, 1<<20)...))
	put("_CommonRedist/x/setup.exe", FakePE(".vmp0"))
	put("EasyAntiCheat/EasyAntiCheat_EOS_Setup.exe", []byte("x"))
	r, err := Scan(d)
	if err != nil || filepath.Base(r.Exe) != "Game-Win64-Shipping.exe" || len(r.Marks) != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	put("Bin/Game-Win64-Shipping.exe", make([]byte, 64<<10)) // garbage
	if _, err := Scan(d); err == nil {
		t.Error("an unreadable exe must be reported, not treated as clean")
	}
}
