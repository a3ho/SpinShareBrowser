package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestCreatePlaylistGeneratesPNGAndNotificationsParse(t *testing.T) {
	var mu sync.Mutex
	var gotPNG []byte
	playlists := []map[string]any{}
	notifsHTML := `<html><body>
		<a class="notification-item" href="/notification/clear/42?returnUrl=https://spinsha.re/">
			<div class="cover" style="background-image: url('https://spinshare.b-cdn.net/uploads/thumbnail/spinshare_abcd.jpg')"></div>
			<div class="notification-text">  New   review  on  Test Chart </div>
		</a>
	</body></html>`

	client, _ := setupUpstreamTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			_, _ = w.Write([]byte(notifsHTML))
		case r.Method == http.MethodGet && r.URL.Path == "/notification/clear/42":
			notifsHTML = `<html><body></body></html>`
			_, _ = w.Write([]byte(notifsHTML))
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/7/playlists":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": playlists})
		case r.Method == http.MethodGet && r.URL.Path == "/playlist/create":
			_, _ = w.Write([]byte(`<html><form><input name="form[_token]" value="csrf_pl_1"></form></html>`))
		case r.Method == http.MethodPost && r.URL.Path == "/playlist/create":
			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(400)
				return
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					w.WriteHeader(400)
					return
				}
				if p.FormName() == "form[coverPath]" {
					gotPNG, _ = io.ReadAll(p)
				}
			}
			playlists = append(playlists, map[string]any{"id": 77, "title": "My List", "songs": 0})
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))

	created, err := client.CreatePlaylist(context.Background(), "My List", "Desc")
	if err != nil || created.ID != 77 {
		t.Fatalf("CreatePlaylist failed: %+v err=%v", created, err)
	}
	img, err := png.Decode(bytes.NewReader(gotPNG))
	if err != nil || img.Bounds().Dx() != 512 || img.Bounds().Dy() != 512 {
		t.Fatalf("expected valid 512x512 PNG cover, got err=%v", err)
	}

	// Notifications fetch & clear.
	notifs, err := client.FetchNotifications(context.Background())
	if err != nil || notifs.Unread != 1 || notifs.Notifications[0].ID != 42 {
		t.Fatalf("FetchNotifications mismatch: %+v err=%v", notifs, err)
	}
	if notifs.Notifications[0].Text != "New review on Test Chart" {
		t.Fatalf("notification whitespace collapse failed: %q", notifs.Notifications[0].Text)
	}
	if notifs.Notifications[0].Icon == nil || !strings.Contains(*notifs.Notifications[0].Icon, "spinshare_abcd.jpg") {
		t.Fatalf("notification icon parse failed: %v", notifs.Notifications[0].Icon)
	}
	rem, err := client.ClearNotification(context.Background(), 42)
	if err != nil || rem != 0 {
		t.Fatalf("ClearNotification failed: rem=%d err=%v", rem, err)
	}
}
