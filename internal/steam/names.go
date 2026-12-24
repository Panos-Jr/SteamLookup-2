package steam

import (
	"context"
	"encoding/json"
	"net/url"
	"time"

	"steamlookup/internal/netx"
)

// Names returns display names for app IDs. It uses the same catalogue
// endpoint as Images, so several IDs are resolved in one request.
func Names(ctx context.Context, c *netx.Client, ids []int) map[int]string {
	out := map[int]string{}
	for len(ids) > 0 {
		n := min(len(ids), 50)
		type id struct {
			AppID int `json:"appid"`
		}
		var l []id
		for _, i := range ids[:n] {
			l = append(l, id{i})
		}
		ids = ids[n:]
		q := map[string]any{
			"context":      map[string]string{"language": "english", "country_code": "US"},
			"data_request": map[string]bool{"include_basic_info": true},
			"ids":          l,
		}
		b, _ := json.Marshal(q)
		var raw struct {
			Response struct {
				Items []struct {
					AppID int    `json:"appid"`
					Name  string `json:"name"`
				} `json:"store_items"`
			} `json:"response"`
		}
		if _, err := c.GetJSON(ctx, netx.Request{
			URL: "https://api.steampowered.com/IStoreBrowseService/GetItems/v1/?input_json=" + url.QueryEscape(string(b)),
			TTL: 24 * time.Hour}, &raw); err != nil {
			continue
		}
		for _, it := range raw.Response.Items {
			if it.Name != "" {
				out[it.AppID] = it.Name
			}
		}
	}
	return out
}