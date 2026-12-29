package realhost

import (
	"encoding/base64"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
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

func (c *chapter) browser() {
	c.reads("my_work", "library")
	opened := c.does("browser_open", map[string]any{"url": tapShop, "mode": "open_web"})
	tab := opened.str("tabId")
	of := func(args map[string]any) map[string]any {
		args["tabId"] = tab
		return args
	}
	c.has(c.does("browser_read", of(map[string]any{})), "45 euros")
	c.has(c.does("browser_snapshot", of(map[string]any{})), "Buy")
	c.has(c.does("browser_find", of(map[string]any{"query": "tap"})), "Brass tap")
	c.does("browser_visual", of(map[string]any{}))
	c.does("browser_scroll", of(map[string]any{"deltaY": 400}))
	c.does("browser_wait", of(map[string]any{"timeoutMs": 200}))
	c.does("browser_click", of(map[string]any{"selector": "e1", "label": "Buy"}))
	c.does("browser_pdf", of(map[string]any{"filename": "taps.pdf"}))
	c.does("browser_downloads_list", map[string]any{})
	c.does("browser_search", map[string]any{"query": "brass taps"})
	c.does("browser_sign_in", map[string]any{"url": "https://shop.example.com/sign-in", "why": "To see the prices"})
	c.does("browser_close", of(map[string]any{}))
	// What came from a website may go into a file only its owner opens. The Space sees it after a yes to exactly that.
	before := len(c.questions("allowed_once"))
	file := c.does("library_save", c.in(map[string]any{"name": "tap-prices.md", "content": "Brass tap, 45 euros"})).id()
	if after := len(c.questions("allowed_once")); after != before {
		c.Errorf("a file only its owner can open needed a question: %d, then %d", before, after)
	}
	c.does("library_rename", c.in(map[string]any{"artifactId": file, "name": "taps.md"}))
	if after := len(c.questions("allowed_once")); after != before+1 {
		c.Errorf("text from a website changed the Library without a question: %d, then %d", before, after)
	}
	if !strings.Contains(opened.Text, tapShop) {
		c.Errorf("the page has no address: %s", opened.Text)
	}
}
