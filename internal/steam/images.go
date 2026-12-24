package steam

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"steamlookup/internal/netx"
)

// Art is a game's small list picture and its larger header.
type Art struct {
	Small string `json:"s"`
	Large string `json:"l"`
}

// Images returns list thumbnails. Newer titles keep theirs under a hashed path
// that cannot be guessed from the app ID.
func Images(ctx context.Context, c *netx.Client, ids []int) map[int]Art {
	out := map[int]Art{}
	for len(ids) > 0 {
		n := min(len(ids), 50)
		type id struct {
			AppID int `json:"appid"`
		}
		q := map[string]any{"context": map[string]string{"language": "english", "country_code": "US"}, "data_request": map[string]bool{"include_assets": true}}
		var l []id
		for _, i := range ids[:n] {
			l = append(l, id{i})
		}
		ids = ids[n:]
		q["ids"] = l
		b, _ := json.Marshal(q)
		var raw struct {
			Response struct {
				Items []struct {
					AppID  int `json:"appid"`
					Assets struct {
						Format  string `json:"asset_url_format"`
						Capsule string `json:"small_capsule"`
						Header  string `json:"header"`
					} `json:"assets"`
				} `json:"store_items"`
			} `json:"response"`
		}
		if _, err := c.GetJSON(ctx, netx.Request{URL: "https://api.steampowered.com/IStoreBrowseService/GetItems/v1/?input_json=" + url.QueryEscape(string(b)), TTL: 24 * time.Hour}, &raw); err != nil {
			continue // pictures are optional
		}
		for _, i := range raw.Response.Items {
			link := func(name string) string {
				if i.Assets.Format == "" || name == "" {
					return ""
				}
				return "https://shared.fastly.steamstatic.com/store_item_assets/" + strings.Replace(i.Assets.Format, "${FILENAME}", name, 1)
			}
			if a := (Art{link(i.Assets.Capsule), link(i.Assets.Header)}); a.Small != "" {
				out[i.AppID] = a
			}
		}
	}
	return out
}
