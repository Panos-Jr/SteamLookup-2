package steam

import "testing"

func TestParseAppID(t *testing.T) {
	for in, want := range map[string]int{"1091500": 1091500, " https://store.steampowered.com/app/730/CS/ ": 730, "https://steamdb.info/app/10/": 10,
		"https://steamcommunity.com/app/440": 440, "steam://run/620": 620, "portal 2": 0, "": 0, "https://evil.example/app/5": 0} {
		if g, _ := ParseAppID(in); g != want {
			t.Errorf("%q: %d", in, g)
		}
	}
}

func TestStorePage(t *testing.T) {
	d, ok := parseStorePage(`<div id="appHubAppName" class="apphub_AppName">A &amp; B</div>
<div class="DRM_notice"> Incorporates 3rd-party DRM: Denuvo Anti-tamper </div>
<div class="DRM_notice"> Requires 3rd-Party Account:&nbsp;EA Account&nbsp;</div>
<div class="anticheat_section DRM_notice" ><div>Uses Kernel Level Anti-Cheat</div><div class="anticheat_name">EA Javelin<span class="x"></span></div></div>`)
	if !ok || d.Name != "A & B" || d.DRM != "Denuvo Anti-tamper" || d.Account != "EA Account" || !d.Kernel || len(d.AntiCheat) != 1 {
		t.Errorf("%+v", d)
	}
}
