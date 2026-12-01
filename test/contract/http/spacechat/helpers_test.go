package spacechat

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func says(text string) map[string]any {
	return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}
}

func saysWith(text string, extra map[string]any) map[string]any {
	body := says(text)
	for key, value := range extra {
		body[key] = value
	}
	return body
}

type message struct {
	ID             string `json:"id"`
	Seq            int64  `json:"seq"`
	ConversationID string `json:"conversation_id"`
	ThreadRootID   string `json:"thread_root_id"`
	ReplyCount     int    `json:"reply_count"`
	Content        []struct {
		Text string `json:"text"`
	} `json:"content"`
	Reactions []struct {
		Emoji string `json:"emoji"`
		Count int    `json:"count"`
	} `json:"reactions"`
}

func postSpaceMessage(p *apitest.Person, space, text string) message {
	var out struct {
		Message message `json:"message"`
	}
	p.Do(http.MethodPost, "/v1/spaces/"+space+"/messages", says(text)).Want(http.StatusCreated).Decode(&out)
	return out.Message
}

func spaceMessages(p *apitest.Person, space string) []message {
	var out struct {
		Messages []message `json:"messages"`
	}
	p.Do(http.MethodGet, "/v1/spaces/"+space+"/messages", nil).Want(http.StatusOK).Decode(&out)
	return out.Messages
}

type conversation struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Voice       bool     `json:"voice"`
	CategoryID  *string  `json:"category_id"`
	Position    int      `json:"position"`
	Permissions []string `json:"permissions"`
}

func newChannel(p *apitest.Person, space string, body map[string]any) conversation {
	var out conversation
	p.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations", body).Want(http.StatusCreated).Decode(&out)
	return out
}

func channels(p *apitest.Person, space string) (list []conversation, categories []map[string]any) {
	var out struct {
		Conversations []conversation   `json:"conversations"`
		Categories    []map[string]any `json:"categories"`
	}
	p.Do(http.MethodGet, "/v1/spaces/"+space+"/conversations", nil).Want(http.StatusOK).Decode(&out)
	return out.Conversations, out.Categories
}

func hasChannel(list []conversation, id string) bool {
	for _, item := range list {
		if item.ID == id {
			return true
		}
	}
	return false
}

func postIn(p *apitest.Person, space, channel, text string) message {
	var out struct {
		Message message `json:"message"`
	}
	p.Do(http.MethodPost, "/v1/spaces/"+space+"/conversations/"+channel+"/messages", says(text)).
		Want(http.StatusCreated).Decode(&out)
	return out.Message
}

func refused(t *testing.T, r apitest.Response) {
	t.Helper()
	if r.Code != http.StatusForbidden && r.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 403 or 404: %s", r.Code, r.Body.String())
	}
}

func role(p *apitest.Person, space, name string, permissions ...string) string {
	var out struct {
		ID string `json:"id"`
	}
	p.Do(http.MethodPost, "/v1/spaces/"+space+"/roles", map[string]any{"name": name, "permissions": permissions}).
		Want(http.StatusCreated).Decode(&out)
	return out.ID
}

func grant(owner *apitest.Person, space string, member *apitest.Person, roleIDs ...string) {
	owner.Do(http.MethodPut, "/v1/spaces/"+space+"/members/"+member.ID+"/roles", map[string]any{"role_ids": roleIDs}).
		Want(http.StatusOK)
}

func pngBytes(t *testing.T, size int) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, size, size))
	for x := 0; x < size; x++ {
		for y := 0; y < size; y++ {
			picture.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 200, A: 255})
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, picture); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
