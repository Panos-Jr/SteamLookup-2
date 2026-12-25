// Command devserver runs the app in an ordinary browser for UI development,
// and can print a lookup: devserver -appid 1091500
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"context"
	"steamlookup/internal/core"
	"steamlookup/internal/drm"
	"steamlookup/internal/netx"
	"steamlookup/internal/steam"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8123", "listen address")
	appid := flag.Int("appid", 0, "print one lookup and exit")
	flag.Parse()
	tmp := filepath.Join(os.TempDir(), "steamlookup-dev")
	if *appid != 0 {
		e := drm.NewEngine(netx.New(filepath.Join(tmp, "cache")))
		r := e.Lookup(context.Background(), *appid, false, nil, nil)
		b, _ := json.MarshalIndent(r, "", " ")
		fmt.Println(string(b))
		return
	}
	c := core.New(tmp, filepath.Join(tmp, "cache"))
	var mu sync.Mutex
	subs := map[chan []byte]bool{}
	c.Emit = func(ev string, d any) {
		b, _ := json.Marshal(map[string]any{"event": ev, "data": d})
		mu.Lock()
		defer mu.Unlock()
		for s := range subs {
			select {
			case s <- b:
			default:
			}
		}
	}
	c.Start(context.Background())
	http.Handle("/", http.FileServer(http.Dir("frontend")))
	http.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		ch := make(chan []byte, 256)
		mu.Lock()
		subs[ch] = true
		mu.Unlock()
		defer func() { mu.Lock(); delete(subs, ch); mu.Unlock() }()
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		for {
			select {
			case b := <-ch:
				fmt.Fprintf(w, "data: %s\n\n", b)
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	http.HandleFunc("/call/", func(w http.ResponseWriter, r *http.Request) {
		var a []json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&a)
		arg := func(i int, v any) {
			if i < len(a) {
				_ = json.Unmarshal(a[i], v)
			}
		}
		var out any
		var err error
		switch filepath.Base(r.URL.Path) {
		case "Search":
			var q steam.Query
			arg(0, &q)
			out, err = c.Search(q)
		case "Lookup":
			var id int
			var f bool
			arg(0, &id)
			arg(1, &f)
			c.Lookup(id, f)
		case "SearchWiki":
			var term string
			arg(0, &term)
			out, err = c.SearchWiki(term)
		case "LookupWiki":
			var page string
			arg(0, &page)
			c.LookupWiki(page)
		case "DenuvoList":
			out = c.DenuvoList()
		case "Installed":
			out = c.Installed()
		case "Images":
			var ids []int
			arg(0, &ids)
			out = c.Images(ids)
		case "WatchView":
			out = c.WatchView()
		case "WatchSet":
			var id int
			var name, state string
			var on bool
			arg(0, &id)
			arg(1, &name)
			arg(2, &state)
			arg(3, &on)
			out = c.WatchSet(id, name, state, on)
		case "WatchLibrary":
			var on bool
			arg(0, &on)
			out = c.WatchLibrary(on)
		case "ApplyManifest":
			var id int
			var tool string
			var restart bool
			arg(0, &id)
			arg(1, &tool)
			arg(2, &restart)
			out = c.ApplyManifest(id, tool, restart)
		case "RemoveManifest":
			var id int
			arg(0, &id)
			out = c.RemoveManifest(id)
		case "AppliedView":
			out = c.AppliedView()
		case "HubcapStats":
			out = c.HubcapStats()
		case "OSTDeploy":
			var id int
			arg(0, &id)
			out, err = c.OSTDeploy(id)
		case "OSTDeployExe":
			var id int
			var exe string
			arg(0, &id)
			arg(1, &exe)
			out, err = c.OSTDeployExe(id, exe)
		case "OSTExeCandidates":
			var id int
			arg(0, &id)
			out, err = c.OSTExeCandidates(id)
		case "OSTRemove":
			var id int
			arg(0, &id)
			out, err = c.OSTRemove(id)
		case "OSTLaunch":
			var id int
			arg(0, &id)
			err = c.OSTLaunch(id)
		case "OSTInstall":
			out, err = c.OSTInstall()
		case "OSTAssetsStatus":
			out = c.OSTAssetsStatus()
		case "OSTStatus":
			out = c.OSTStatus()
		case "OSTSetEnabled":
			var on bool
			arg(0, &on)
			out, err = c.OSTSetEnabled(on)
		case "CloudRedirectInstall":
			out, err = c.CloudRedirectInstall()
		case "CloudRedirectRemove":
			out, err = c.CloudRedirectRemove()
		case "DownloadSources":
			var id int
			var name string
			arg(0, &id)
			arg(1, &name)
			out = c.DownloadSources(id, name)
		case "SavesView":
			out = c.Saves.View()
		case "SaveHistory":
			var id int
			arg(0, &id)
			out, err = c.SaveHistory(id)
		case "SaveSignIn":
			err = c.SaveSignIn(func(u string) { fmt.Println("OPEN", u) })
		case "SaveSignOut":
			c.Saves.SignOut()
		case "SaveCleanup":
			out = c.SaveCleanup()
		case "SaveAdd", "SaveRemove", "SaveCheck", "SaveSync", "SaveRestore", "SaveFolder", "SaveAuto":
			var id int
			var a1 string
			var b1, b2 bool
			arg(0, &id)
			arg(1, &a1)
			arg(1, &b1)
			arg(2, &b2)
			switch filepath.Base(r.URL.Path) {
			case "SaveAdd":
				c.SaveAdd(id)
			case "SaveRemove":
				c.SaveRemove(id)
			case "SaveCheck":
				c.SaveCheck(id)
			case "SaveSync":
				c.SaveSync(id, a1)
			case "SaveRestore":
				c.SaveRestore(id, a1)
			case "SaveFolder":
				err = c.SaveFolder(id, a1)
			case "SaveAuto":
				c.Saves.SetAuto(id, b1, b2)
			}
		case "RestartSteam":
			err = c.RestartSteam()
		case "ScanInstalled":
			c.ScanInstalled()
		case "GetSettings":
			out = c.Settings()
		case "SaveSettings":
			var s core.Settings
			arg(0, &s)
			err = c.SaveSettings(s)
		case "ClearCache":
			c.ClearCache()
		}
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	fmt.Println("http://" + *addr)
	fmt.Println(http.ListenAndServe(*addr, nil))
}