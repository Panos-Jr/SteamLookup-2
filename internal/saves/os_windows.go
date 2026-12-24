package saves

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func blob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func take(o *windows.DataBlob) []byte {
	out := append([]byte{}, unsafe.Slice(o.Data, o.Size)...)
	_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(o.Data)))
	return out
}

// protect encrypts so that only this Windows user can read it back.
func protect(b []byte) ([]byte, error) {
	var o windows.DataBlob
	if err := windows.CryptProtectData(blob(b), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &o); err != nil {
		return nil, err
	}
	return take(&o), nil
}

func unprotect(b []byte) ([]byte, error) {
	var o windows.DataBlob
	if err := windows.CryptUnprotectData(blob(b), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &o); err != nil {
		return nil, err
	}
	return take(&o), nil
}

// processes lists the full paths of all running programs that can be queried.
func processes() ([]string, error) {
	s, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(s)
	var out []string
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(s, &e); err == nil; err = windows.Process32Next(s, &e) {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.ProcessID)
		if err != nil {
			continue
		}
		buf := make([]uint16, 1024)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil {
			out = append(out, windows.UTF16ToString(buf[:n]))
		}
		_ = windows.CloseHandle(h)
	}
	return out, nil
}

// SystemRoots returns the folders templates refer to.
func SystemRoots(steamDir, gameDir string) Roots {
	r := Roots{"steam": {steamDir}, "game": {gameDir}}
	for k, v := range map[string]string{"userprofile": "USERPROFILE", "appdata": "APPDATA", "localappdata": "LOCALAPPDATA", "programdata": "PROGRAMDATA",
		"public": "PUBLIC", "windir": "WINDIR", "programfiles": "PROGRAMFILES", "programfiles(x86)": "PROGRAMFILES(X86)"} {
		if x := os.Getenv(v); x != "" {
			r[k] = []string{x}
		}
	}
	if d, err := windows.KnownFolderPath(windows.FOLDERID_Documents, 0); err == nil {
		r["documents"] = []string{d}
	}
	active := ""
	if k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Valve\Steam\ActiveProcess`, registry.QUERY_VALUE); err == nil {
		if v, _, err := k.GetIntegerValue("ActiveUser"); err == nil && v != 0 {
			active = strconv.FormatUint(v, 10)
		}
		k.Close()
	}
	r["uid"] = steamUsers(steamDir, active)
	return r
}

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// SetStartup makes the program start hidden with Windows, or stops that.
func SetStartup(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		if err := k.DeleteValue("SteamLookup"); err != nil && err != registry.ErrNotExist {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue("SteamLookup", `"`+exe+`" --background`)
}

// startupShortcut is where the original program put its autostart entry.
func startupShortcut() string {
	return filepath.Join(os.Getenv("APPDATA"), strings.ReplaceAll(`Microsoft/Windows/Start Menu/Programs/Startup/SteamLookup Save Sync.lnk`, "/", `\`))
}
