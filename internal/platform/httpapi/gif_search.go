package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
)

const defaultGifAPIBase = "https://api.klipy.com/api/v1"

type GifSearchItem struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	PreviewURL string `json:"preview_url"`
	URL        string `json:"url"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
}

func gifAPIKey() string {
	return strings.TrimSpace(config.Getenv("MISTY_GIF_API_KEY"))
}

func gifAPIBase() string {
	if custom := strings.TrimSpace(config.Getenv("MISTY_GIF_API_BASE")); custom != "" {
		return strings.TrimRight(custom, "/")
	}
	return defaultGifAPIBase
}

func (s *SpacesService) GifStatus() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authenticatedUser(w, r, s.database); !ok {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"enabled": gifAPIKey() != ""})
	}
}

func (s *SpacesService) GifSearch() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authenticatedUser(w, r, s.database); !ok {
			return
		}
		key := gifAPIKey()
		if key == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "gif_search_disabled", "message": "GIF search is not configured on this server."})
			return
		}
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		if len(query) > 120 {
			query = query[:120]
		}
		var endpoint string
		if query == "" {
			endpoint = gifAPIBase() + "/" + url.PathEscape(key) + "/gifs/trending?per_page=24"
		} else {
			endpoint = gifAPIBase() + "/" + url.PathEscape(key) + "/gifs/search?q=" + url.QueryEscape(query) + "&per_page=24"
		}
		items, err := fetchProxiedGifs(r.Context(), endpoint)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"code": "gif_search_failed", "message": "Could not load GIF results right now."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func (s *SpacesService) GifTrending() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authenticatedUser(w, r, s.database); !ok {
			return
		}
		key := gifAPIKey()
		if key == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "gif_search_disabled", "message": "GIF search is not configured on this server."})
			return
		}
		endpoint := gifAPIBase() + "/" + url.PathEscape(key) + "/gifs/trending?per_page=24"
		items, err := fetchProxiedGifs(r.Context(), endpoint)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"code": "gif_search_failed", "message": "Could not load trending GIFs right now."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

type klipyMediaVariant struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type klipyFormatSet struct {
	GIF  klipyMediaVariant `json:"gif"`
	WebP klipyMediaVariant `json:"webp"`
}

type klipyGifEntry struct {
	ID         any    `json:"id"`
	Slug       string `json:"slug"`
	Title      string `json:"title"`
	PreviewURL string `json:"preview_url"`
	URL        string `json:"url"`
	File       struct {
		HD klipyFormatSet `json:"hd"`
		MD klipyFormatSet `json:"md"`
		SM klipyFormatSet `json:"sm"`
		XS klipyFormatSet `json:"xs"`
	} `json:"file"`
}

func safeHTTPSURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return ""
	}
	return parsed.String()
}

func fetchProxiedGifs(ctx context.Context, endpoint string) ([]GifSearchItem, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	// Never forward user identity, cookies, or IP metadata to the third-party GIF service.
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Misty-Server/1.0")
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, http.ErrHandlerTimeout
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	var decoded struct {
		Data struct {
			Data []klipyGifEntry `json:"data"`
		} `json:"data"`
		Items []klipyGifEntry `json:"items"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, err
	}
	entries := decoded.Data.Data
	if len(entries) == 0 {
		entries = decoded.Items
	}
	out := make([]GifSearchItem, 0, len(entries))
	for _, entry := range entries {
		full := safeHTTPSURL(firstNonEmpty(
			entry.File.MD.GIF.URL,
			entry.File.HD.GIF.URL,
			entry.File.SM.GIF.URL,
			entry.URL,
		))
		preview := safeHTTPSURL(firstNonEmpty(
			entry.File.SM.WebP.URL,
			entry.File.SM.GIF.URL,
			entry.File.XS.GIF.URL,
			entry.PreviewURL,
			full,
		))
		if full == "" || preview == "" {
			continue
		}
		idStr := entry.Slug
		if idStr == "" {
			if raw, err := json.Marshal(entry.ID); err == nil {
				idStr = strings.Trim(string(raw), `"`)
			}
		}
		if idStr == "" {
			idStr = full
		}
		w := entry.File.MD.GIF.Width
		h := entry.File.MD.GIF.Height
		if w == 0 {
			w = entry.File.SM.GIF.Width
			h = entry.File.SM.GIF.Height
		}
		out = append(out, GifSearchItem{
			ID:         idStr,
			Title:      strings.TrimSpace(entry.Title),
			PreviewURL: preview,
			URL:        full,
			Width:      w,
			Height:     h,
		})
		if len(out) >= 24 {
			break
		}
	}
	return out, nil
}
