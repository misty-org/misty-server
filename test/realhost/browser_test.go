package realhost

import (
	"encoding/base64"
	"fmt"
	"maps"
	"path/filepath"
	"sync"

	"github.com/misty-org/misty-server/internal/platform/security"
)

const tapShop = "https://shop.example.com/taps"

// browserStandIn is what Misty's app answers for its browser and its key. Chromium itself is tested in the app.
func (w *world) browserStandIn() func(ask map[string]any) (any, error) {
	var mu sync.Mutex
	type page struct{ job, url string }
	open, opened := map[string]page{}, 0
	return func(ask map[string]any) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		job, _ := ask["job_id"].(string)
		switch ask["ask"] {
		case "browser_done":
			maps.DeleteFunc(open, func(_ string, page page) bool { return page.job == job })
			return map[string]any{}, nil
		case "sign_card":
			version, _ := ask["version"].(float64)
			payload, _ := ask["payload"].(string)
			return map[string]any{"device_id": w.mac.id,
				"signature": w.mac.sign(w.T, security.DomainBotCard, []byte(payload), int64(version))}, nil
		case "browser":
		default:
			return nil, fmt.Errorf("the stand-in has no answer for %v", ask)
		}
		given, _ := ask["arguments"].(map[string]any)
		text := func(name string) string { value, _ := given[name].(string); return value }
		tab := text("tabId")
		answer := func(more map[string]any) (any, error) {
			if open[tab].job != job {
				return nil, fmt.Errorf("that page is closed")
			}
			page := map[string]any{"tabId": tab, "url": open[tab].url, "title": "Taps"}
			for name, value := range more {
				page[name] = value
			}
			return page, nil
		}
		switch ask["action"] {
		case "open", "search":
			opened++
			tab = fmt.Sprintf("bot-page-%d", opened)
			open[tab] = page{job, text("url")}
			if ask["action"] == "search" {
				open[tab] = page{job, "https://search.example.com/?q=" + text("query")}
			}
			return answer(nil)
		case "read":
			return answer(map[string]any{"text": "Brass tap, 45 euros", "truncated": false})
		case "snapshot":
			return answer(map[string]any{"tree": "button \"Buy\" [ref=e1]", "truncated": false})
		case "find":
			return answer(map[string]any{"query": text("query"), "matches": []any{map[string]any{"text": "Brass tap"}}})
		case "visual":
			picture := base64.StdEncoding.EncodeToString([]byte("a picture"))
			return answer(map[string]any{"image": map[string]any{"data": picture, "mime": "image/jpeg"}})
		case "pdf":
			folder, _ := ask["folder"].(string)
			file := filepath.Join(folder, "taps.pdf")
			w.write(file, "%PDF-1.7", 0o600)
			return answer(map[string]any{"file": map[string]any{"name": "taps.pdf", "path": file, "bytes": 8}})
		case "downloads_list":
			return map[string]any{"downloads": []any{}}, nil
		case "close":
			page, err := answer(map[string]any{"closed": true})
			delete(open, tab)
			return page, err
		default:
			return answer(map[string]any{"clicked": text("selector")})
		}
	}
}
