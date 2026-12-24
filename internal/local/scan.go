package local

import (
	"debug/pe"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Mark is one technology recognised in the files.
type Mark struct {
	ID     string `json:"id"`
	Detail string `json:"detail"`
	Weak   bool   `json:"weak"` // an indication, not proof
}

// Result of scanning one game folder.
type Result struct {
	Exe      string `json:"exe"` // main executable, relative to the game folder
	Marks    []Mark `json:"marks"`
	SteamAPI bool   `json:"steamApi"`
	Summary  string `json:"summary"`
}

const maxFiles = 60000

// Files whose presence identifies a component. Keys are lower case.
var fileMarks = map[string]string{
	"uplay_r1_loader.dll":                 "ubisoft",
	"uplay_r1_loader64.dll":               "ubisoft",
	"uplay_r2_loader.dll":                 "ubisoft",
	"uplay_r2_loader64.dll":               "ubisoft",
	"upc_r1_loader64.dll":                 "ubisoft",
	"upc_r2_loader64.dll":                 "ubisoft",
	"xlive.dll":                           "gfwl",
	"start_protected_game.exe":            "eac",
	"easyanticheat_eos_setup.exe":         "eac",
	"easyanticheat_setup.exe":             "eac",
	"easyanticheat.sys":                   "eac",
	"beservice.exe":                       "battleye",
	"beservice_x64.exe":                   "battleye",
	"beclient_x64.dll":                    "battleye",
	"eaanticheat.installer.exe":           "ea-ac",
	"eaanticheat.gameservicelauncher.exe": "ea-ac",
	"randgrid.sys":                        "ricochet",
	"gameguard.des":                       "gameguard",
	"x3.xem":                              "xigncode",
	"xhunter1.sys":                        "xigncode",
	"equ8_conf.json":                      "equ8",
	"pbsvc.exe":                           "punkbuster",
	"denuvo-anti-cheat-installer.exe":     "denuvo-ac",
}

// Section names left behind by protectors.
var sectionMarks = map[string]string{
	".vmp0": "vmprotect", ".vmp1": "vmprotect", ".vmp2": "vmprotect",
	".themida": "themida", ".winlice": "themida",
	".enigma1": "enigma", ".enigma2": "enigma",
	".securom": "securom", ".cms_t": "securom", ".cms_d": "securom",
	"stxt774": "safedisc", "stxt371": "safedisc",
	".sforce3": "starforce", ".ps4": "starforce",
}

var skipDirs = map[string]bool{
	"_commonredist": true, "commonredist": true, "redist": true, "_redist": true, "redistributables": true,
	"directx": true, "vcredist": true, "dotnet": true, "support": true, "__installer": true,
	"artbook": true, "soundtrack": true, "ost": true, ".git": true, "node_modules": true,
}

var skipExe = []string{
	"unins", "setup", "install", "crash", "redist", "report", "launcher", "helper", "updater", "vc_", "dxsetup",
	"dotnet", "easyanticheat", "beservice", "eaanticheat", "start_protected", "cefprocess", "cefsubprocess", "touchup",
	"cleanup", "ffmpeg", "7z", "webview", "subprocess", "benchmark", "config", "editor",
}

type exe struct {
	path string
	size int64
	pref int
}

// Scan inspects a game folder.
func Scan(dir string) (Result, error) {
	res := Result{Marks: []Mark{}}
	var exes []exe
	seen := map[string]bool{}
	mark := func(m Mark) {
		if !seen[m.ID] {
			seen[m.ID] = true
			res.Marks = append(res.Marks, m)
		}
	}
	token := false
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir {
				return err
			}
			return nil // unreadable subfolder: carry on
		}
		name := strings.ToLower(d.Name())
		if d.IsDir() {
			if p != dir && skipDirs[name] {
				return fs.SkipDir
			}
			return nil
		}
		if n++; n > maxFiles {
			return fs.SkipAll
		}
		if m, ok := fileMarks[name]; ok {
			mark(Mark{ID: m, Detail: "Found " + d.Name() + " in the game folder."})
		}
		switch name {
		case "steam_api.dll", "steam_api64.dll":
			res.SteamAPI = true
		case "dbdata.dll":
			token = true
		}
		if strings.HasSuffix(name, ".exe") {
			for _, s := range skipExe {
				if strings.Contains(name, s) {
					return nil
				}
			}
			if i, err := d.Info(); err == nil && i.Size() > 32<<10 {
				e := exe{p, i.Size(), 0}
				if strings.Contains(name, "shipping") {
					e.pref = 1
				}
				exes = append(exes, e)
			}
		}
		return nil
	})
	if err != nil {
		return res, errors.New("the game folder could not be read")
	}
	if len(exes) == 0 {
		res.Summary = "No game .exe found in the folder."
		if len(res.Marks) > 0 {
			res.Summary = "Recognised components by file name; no main .exe found."
		}
		return res, nil
	}
	sort.SliceStable(exes, func(i, j int) bool {
		if exes[i].pref != exes[j].pref {
			return exes[i].pref > exes[j].pref
		}
		return exes[i].size > exes[j].size
	})
	read := 0
	for i, x := range exes {
		if i == 4 {
			break
		}
		info, err := inspect(x.path)
		if err != nil {
			continue
		}
		if read++; read == 1 {
			res.Exe, _ = filepath.Rel(dir, x.path)
		}
		base := filepath.Base(x.path)
		res.SteamAPI = res.SteamAPI || info.steam
		if info.stub {
			mark(Mark{ID: "steamstub", Detail: base + " carries Steam's DRM wrapper (.bind section)."})
		}
		for id, sec := range info.protect {
			mark(Mark{ID: id, Detail: base + " contains the section " + sec + "."})
		}
		if score := info.denuvo(x.size, token); score >= 3 {
			mark(Mark{ID: "denuvo", Weak: true, Detail: base + " is laid out like a Denuvo-protected file. This is an estimate, not proof."})
		}
	}
	if read == 0 {
		return res, fmt.Errorf("%s could not be read as a Windows program", filepath.Base(exes[0].path))
	}
	res.Summary = summarise(res)
	return res, nil
}

var markNames = map[string]string{
	"steamstub": "Steam DRM wrapper", "denuvo": "Denuvo-like layout", "vmprotect": "VMProtect", "themida": "Themida",
	"enigma": "Enigma Protector", "securom": "SecuROM", "safedisc": "SafeDisc", "starforce": "StarForce",
	"ubisoft": "Ubisoft Connect files", "gfwl": "Games for Windows LIVE", "eac": "Easy Anti-Cheat", "battleye": "BattlEye",
	"ea-ac": "EA anti-cheat", "ricochet": "RICOCHET", "gameguard": "GameGuard", "xigncode": "XIGNCODE3", "equ8": "EQU8",
	"punkbuster": "PunkBuster", "denuvo-ac": "Denuvo Anti-Cheat",
}

func summarise(r Result) string {
	var p []string
	for _, m := range r.Marks {
		p = append(p, markNames[m.ID])
	}
	s := "Checked " + filepath.Base(r.Exe) + ": "
	switch {
	case len(p) > 0:
		return s + strings.Join(p, ", ") + "."
	case r.SteamAPI:
		return s + "no DRM wrapper. It uses the Steam API, which may or may not check ownership."
	}
	return s + "no DRM wrapper and no Steam API."
}

type peInfo struct {
	is64    bool
	stub    bool
	steam   bool
	protect map[string]string
	odd     int     // unusual section names seen in Denuvo builds
	bigCode int     // executable sections above 24 MB
	dense   float64 // highest sampled entropy among those
}

// Uncommon names that show up together in executables processed by Denuvo.
var denuvoSections = map[string]bool{
	".arch": true, ".srdata": true, ".xpdata": true, ".xtext": true, ".xtls": true, ".xcode": true, ".link": true, ".ecode": true,
}

func (p peInfo) denuvo(size int64, token bool) int {
	if !p.is64 || size < 40<<20 {
		return 0
	}
	s := 0
	if p.odd >= 2 {
		s += 2
	} else if p.odd == 1 {
		s++
	}
	if p.bigCode >= 2 {
		s++
	}
	if p.bigCode >= 1 && p.dense > 7.2 {
		s++
	}
	if token {
		s++
	}
	return s
}

// inspect reads headers and small samples only, so even a 500 MB executable
// takes a few milliseconds.
func inspect(path string) (info peInfo, err error) {
	defer func() { // protected files can have deliberately broken tables
		if r := recover(); r != nil {
			err = errors.New("malformed executable")
		}
	}()
	f, err := os.Open(path)
	if err != nil {
		return info, err
	}
	defer f.Close()
	p, err := pe.NewFile(f)
	if err != nil {
		return info, err
	}
	defer p.Close()
	if p.OptionalHeader == nil || len(p.Sections) == 0 {
		return info, errors.New("not a Windows program")
	}
	info.protect = map[string]string{}
	_, info.is64 = p.OptionalHeader.(*pe.OptionalHeader64)
	for _, s := range p.Sections {
		name := strings.ToLower(strings.TrimRight(s.Name, "\x00 "))
		if name == ".bind" {
			info.stub = true
		}
		if id := sectionMarks[name]; id != "" {
			info.protect[id] = s.Name
		}
		if denuvoSections[name] {
			info.odd++
		}
		if s.Characteristics&0x20000000 != 0 && s.Size > 24<<20 {
			info.bigCode++
			info.dense = math.Max(info.dense, sample(f, int64(s.Offset), int64(s.Size)))
		}
	}
	info.steam = importsSteam(p)
	return info, nil
}

func importsSteam(p *pe.File) (ok bool) {
	defer func() { _ = recover() }()
	syms, err := p.ImportedSymbols()
	if err != nil {
		return false
	}
	for _, s := range syms {
		if strings.Contains(strings.ToLower(s), ":steam_api") {
			return true
		}
	}
	return false
}

// sample estimates entropy (0 to 8 bits per byte) from eight spread-out blocks.
func sample(r io.ReaderAt, off, size int64) float64 {
	const block = 32 << 10
	buf := make([]byte, block)
	best := 0.0
	for i := int64(0); i < 8; i++ {
		n, _ := r.ReadAt(buf, off+size/8*i)
		if n < 4096 {
			continue
		}
		var c [256]int
		for _, b := range buf[:n] {
			c[b]++
		}
		h := 0.0
		for _, k := range c {
			if k > 0 {
				q := float64(k) / float64(n)
				h -= q * math.Log2(q)
			}
		}
		best = math.Max(best, h)
	}
	return best
}
