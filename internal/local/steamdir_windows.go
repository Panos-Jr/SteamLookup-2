package local

import (
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

func candidates() []string {
	var out []string
	for _, k := range []struct {
		root registry.Key
		path string
		name string
	}{
		{registry.CURRENT_USER, `Software\Valve\Steam`, "SteamPath"},
		{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Valve\Steam`, "InstallPath"},
		{registry.LOCAL_MACHINE, `SOFTWARE\Valve\Steam`, "InstallPath"},
	} {
		if h, err := registry.OpenKey(k.root, k.path, registry.QUERY_VALUE); err == nil {
			if v, _, err := h.GetStringValue(k.name); err == nil {
				out = append(out, filepath.FromSlash(v))
			}
			h.Close()
		}
	}
	return append(out, `C:\Program Files (x86)\Steam`, `C:\Program Files\Steam`, `D:\Steam`, `E:\Steam`)
}
