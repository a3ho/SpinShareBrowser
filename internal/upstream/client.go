package upstream

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/session"
	"github.com/a3ho/SpinShareBrowser/internal/version"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
	"golang.org/x/net/html"
)

const (
	MaxAPIBytes       = 4 * 1024 * 1024
	MaxUploadZipBytes = 512 * 1024 * 1024
	PublicAPITimeout  = 25 * time.Second
	UploadTimeout     = 600 * time.Second
	UpdateTimeout     = 120 * time.Second
	ReturnURL         = "https://spinsha.re/"
)

var (
	reNotifClearHref  = regexp.MustCompile(`^/notification/clear/(\d+)`)
	reCSSURL          = regexp.MustCompile(`(?i)url\(\s*['"]?([^'")]+)['"]?\s*\)`)
	rePlaylistInput   = regexp.MustCompile(`^playlist_(\d+)$`)
	reLeadingWhitespace = regexp.MustCompile(`\s+`)
)

// UpstreamError represents a structured error code for signed-in web actions.
type UpstreamError struct {
	Code    string
	Message string
	Cause   error
}

func (e *UpstreamError) Error() string {
	if e.Code != "" && e.Message != "" {
		return e.Code + ": " + e.Message
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}
func (e *UpstreamError) Unwrap() error { return e.Cause }

func ErrorCode(err error) string {
	if errors.Is(err, session.ErrSessionExpired) {
		return "session_expired"
	}
	if errors.Is(err, session.ErrNotConnected) {
		return "not_connected"
	}
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue.Code
	}
	return ""
}

// PlaylistSummary matches /api/user/{id}/playlists.
type PlaylistSummary struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	Songs int    `json:"songs"`
	Cover string `json:"cover"`
}

// PlaylistDetail matches /api/playlist/{id}.
type PlaylistDetail struct {
	ID          int64   `json:"id"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Cover       string  `json:"cover"`
	SongIDs     []int64 `json:"songIds"`
}

// ReviewItem matches one entry in /api/song/{id}/reviews.
type ReviewItem struct {
	ID          int64  `json:"id"`
	UserID      int64  `json:"userId"`
	Username    string `json:"username"`
	Avatar      string `json:"avatar"`
	Recommended bool   `json:"recommended"`
	Comment     string `json:"comment"`
	ReviewDate  string `json:"reviewDate"`
}

// ReviewsResponse is returned by GetSongReviews.
type ReviewsResponse struct {
	Average *float64     `json:"average"` // nil when no reviews
	Reviews []ReviewItem `json:"reviews"`
}

// NotificationItem is one unread notification parsed from GET /.
type NotificationItem struct {
	ID   int64   `json:"id"`
	Icon *string `json:"icon"`
	Text string  `json:"text"`
}

// NotificationsResponse is returned by FetchNotifications.
type NotificationsResponse struct {
	Notifications []NotificationItem `json:"notifications"`
	Unread        int                `json:"unread"`
}

// SelectOption is one parsed <option> from /upload.
type SelectOption struct {
	Value int    `json:"value"`
	Label string `json:"label"`
}

// UploadOptions lists available DLC and publication status choices from /upload.
type UploadOptions struct {
	DLC         []SelectOption `json:"dlc"`
	Publication []SelectOption `json:"publication"`
}

// PickedFileHandle is an opaque token representing a native-dialog-selected local ZIP.
type PickedFileHandle struct {
	Token    string `json:"token"`
	FileName string `json:"fileName"`
	Size     int64  `json:"size"`
}

type pickedEntry struct {
	path      string
	fileName  string
	size      int64
	createdAt time.Time
}

// UploadRequest carries chart upload parameters referencing an opaque picker token.
type UploadRequest struct {
	FileToken         string `json:"fileToken"`
	Description       string `json:"description"`
	Tags              string `json:"tags"`
	DLC               int    `json:"dlc"`
	PublicationStatus int    `json:"publicationStatus"`
	IsExplicit        bool   `json:"isExplicit"`
}

// UpdateChartRequest carries chart metadata update parameters.
type UpdateChartRequest struct {
	SongID            int64  `json:"songId"`
	Description       string `json:"description"`
	Tags              string `json:"tags"`
	DLC               int    `json:"dlc"`
	PublicationStatus int    `json:"publicationStatus"`
	IsExplicit        bool   `json:"isExplicit"`
}

// Client handles both read-only public Open API calls and authenticated web actions.
type Client struct {
	sess       *session.Store
	httpClient *http.Client

	pickMu sync.Mutex
	picked map[string]pickedEntry
}

// NewClient constructs an upstream SpinShare client backed by session.Store.
func NewClient(sess *session.Store, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout:   PublicAPITimeout,
			Transport: winutil.NewHTTPTransport(nil),
		}
	}
	return &Client{
		sess:       sess,
		httpClient: httpClient,
		picked:     make(map[string]pickedEntry),
	}
}

// PublicAPIJSON performs a read-only GET or POST against the public Open API (/api/*)
// and returns the raw "data" payload from the {version, status, data} envelope.
func (c *Client) PublicAPIJSON(ctx context.Context, method, apiPath string, reqBody any) (json.RawMessage, error) {
	reqCtx, cancel := context.WithTimeout(ctx, PublicAPITimeout)
	defer cancel()
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, c.sess.Origin()+apiPath, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", version.UserAgent())
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &UpstreamError{Code: "upstream_http_error", Message: fmt.Sprintf("HTTP %d from %s", resp.StatusCode, apiPath)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxAPIBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxAPIBytes {
		return nil, &UpstreamError{Code: "response_too_large", Message: "API response exceeded 4 MiB"}
	}
	var env struct {
		Status int             `json:"status"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, &UpstreamError{Code: "invalid_response", Message: "invalid API JSON", Cause: err}
	}
	if env.Status != 200 {
		return nil, &UpstreamError{Code: "upstream_api_error", Message: fmt.Sprintf("SpinShare API status %d", env.Status)}
	}
	return env.Data, nil
}

// GetUser fetches public user info via GET /api/user/{userId}.
func (c *Client) GetUser(ctx context.Context, userID int64) (json.RawMessage, error) {
	if userID <= 0 {
		return nil, &UpstreamError{Code: "invalid_user_id", Message: "invalid userId"}
	}
	return c.PublicAPIJSON(ctx, http.MethodGet, fmt.Sprintf("/api/user/%d", userID), nil)
}

// SearchUsers searches users by query via POST /api/searchUsers.
func (c *Client) SearchUsers(ctx context.Context, query string) (json.RawMessage, error) {
	return c.PublicAPIJSON(ctx, http.MethodPost, "/api/searchUsers", map[string]string{"searchQuery": query})
}

// GetUserTab fetches a public user profile tab (charts|playlists|reviews|spinplays).
func (c *Client) GetUserTab(ctx context.Context, userID int64, tab string) (json.RawMessage, error) {
	if userID <= 0 {
		return nil, &UpstreamError{Code: "invalid_user_id", Message: "invalid userId"}
	}
	switch tab {
	case "charts", "playlists", "reviews", "spinplays":
	default:
		return nil, &UpstreamError{Code: "invalid_tab", Message: "unsupported user profile tab"}
	}
	return c.PublicAPIJSON(ctx, http.MethodGet, fmt.Sprintf("/api/user/%d/%s", userID, tab), nil)
}

// GetSongReviews fetches public reviews via GET /api/song/{songId}/reviews (zero view increment).
// Properly normalizes upstream empty-review quirk ({average: false} with missing/null reviews).
func (c *Client) GetSongReviews(ctx context.Context, songID int64) (ReviewsResponse, error) {
	if songID <= 0 {
		return ReviewsResponse{}, &UpstreamError{Code: "invalid_song_id", Message: "invalid songId"}
	}
	data, err := c.PublicAPIJSON(ctx, http.MethodGet, fmt.Sprintf("/api/song/%d/reviews", songID), nil)
	if err != nil {
		return ReviewsResponse{}, err
	}
	var rawObj struct {
		Average json.RawMessage `json:"average"`
		Reviews json.RawMessage `json:"reviews"`
	}
	if err := json.Unmarshal(data, &rawObj); err != nil {
		return ReviewsResponse{}, &UpstreamError{Code: "invalid_response", Message: "invalid reviews envelope", Cause: err}
	}
	res := ReviewsResponse{Reviews: []ReviewItem{}}
	avgTrim := strings.TrimSpace(string(rawObj.Average))
	if avgTrim != "" && avgTrim != "false" && avgTrim != "null" {
		var f float64
		if err := json.Unmarshal(rawObj.Average, &f); err == nil {
			res.Average = &f
		}
	}
	revTrim := strings.TrimSpace(string(rawObj.Reviews))
	if revTrim == "" || revTrim == "null" {
		if avgTrim == "false" || avgTrim == "null" || avgTrim == "" {
			return res, nil
		}
		return ReviewsResponse{}, &UpstreamError{Code: "invalid_response", Message: "missing reviews array with non-false average"}
	}
	var rawList []struct {
		ID          int64           `json:"id"`
		Recommended bool            `json:"recommended"`
		Comment     string          `json:"comment"`
		ReviewDate  json.RawMessage `json:"reviewDate"`
		User        struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
			Avatar   string `json:"avatar"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rawObj.Reviews, &rawList); err != nil {
		return ReviewsResponse{}, &UpstreamError{Code: "invalid_response", Message: "invalid reviews list", Cause: err}
	}
	for _, r := range rawList {
		res.Reviews = append(res.Reviews, ReviewItem{
			ID:          r.ID,
			UserID:      r.User.ID,
			Username:    r.User.Username,
			Avatar:      r.User.Avatar,
			Recommended: r.Recommended,
			Comment:     r.Comment,
			ReviewDate:  parseFlexibleDate(r.ReviewDate),
		})
	}
	return res, nil
}

// parseFlexibleDate parses SpinShare's Symfony DateTime JSON object
// ({"date":"2026-12-13 19:33:22.000000","timezone_type":3,"timezone":"UTC"}),
// plain ISO/YMD strings, numeric unix timestamps, or null into a clean date string.
func parseFlexibleDate(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var str string
	if err := json.Unmarshal(trimmed, &str); err == nil {
		return strings.TrimSpace(str)
	}
	var obj struct {
		Date string `json:"date"`
	}
	if err := json.Unmarshal(trimmed, &obj); err == nil && strings.TrimSpace(obj.Date) != "" {
		return strings.TrimSpace(obj.Date)
	}
	var num float64
	if err := json.Unmarshal(trimmed, &num); err == nil && num > 0 {
		sec := int64(num)
		if sec > 1e12 {
			sec /= 1000
		}
		return time.Unix(sec, 0).UTC().Format("2006-01-02 15:04:05")
	}
	return ""
}

// ListMyPlaylists returns the signed-in user's playlists via GET /api/user/{id}/playlists.
func (c *Client) ListMyPlaylists(ctx context.Context) ([]PlaylistSummary, error) {
	ident, err := c.sess.CurrentIdentity()
	if err != nil {
		return nil, err
	}
	return c.ListUserPlaylists(ctx, ident.UserID)
}

// ListUserPlaylists returns a user's playlists via GET /api/user/{id}/playlists.
func (c *Client) ListUserPlaylists(ctx context.Context, userID int64) ([]PlaylistSummary, error) {
	data, err := c.PublicAPIJSON(ctx, http.MethodGet, fmt.Sprintf("/api/user/%d/playlists", userID), nil)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID    int64           `json:"id"`
		Title string          `json:"title"`
		Songs json.RawMessage `json:"songs"`
		Cover string          `json:"cover"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, &UpstreamError{Code: "invalid_response", Message: "invalid playlists payload", Cause: err}
	}
	out := make([]PlaylistSummary, 0, len(raw))
	for _, p := range raw {
		count := 0
		if err := json.Unmarshal(p.Songs, &count); err != nil {
			var arr []json.RawMessage
			if json.Unmarshal(p.Songs, &arr) == nil {
				count = len(arr)
			}
		}
		out = append(out, PlaylistSummary{ID: p.ID, Title: p.Title, Songs: count, Cover: p.Cover})
	}
	return out, nil
}

// GetPlaylistDetail fetches full playlist details including songIds via GET /api/playlist/{id}.
func (c *Client) GetPlaylistDetail(ctx context.Context, playlistID int64) (PlaylistDetail, error) {
	if playlistID <= 0 {
		return PlaylistDetail{}, &UpstreamError{Code: "invalid_playlist_id", Message: "invalid playlistId"}
	}
	data, err := c.PublicAPIJSON(ctx, http.MethodGet, fmt.Sprintf("/api/playlist/%d", playlistID), nil)
	if err != nil {
		return PlaylistDetail{}, err
	}
	var raw struct {
		ID          int64  `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Cover       string `json:"cover"`
		Songs       []struct {
			ID int64 `json:"id"`
		} `json:"songs"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return PlaylistDetail{}, &UpstreamError{Code: "invalid_response", Message: "invalid playlist detail", Cause: err}
	}
	ids := make([]int64, 0, len(raw.Songs))
	for _, s := range raw.Songs {
		if s.ID > 0 {
			ids = append(ids, s.ID)
		}
	}
	return PlaylistDetail{
		ID:          raw.ID,
		Title:       raw.Title,
		Description: raw.Description,
		Cover:       raw.Cover,
		SongIDs:     ids,
	}, nil
}

// CreatePlaylist creates a new playlist with a generated 512x512 RGB diagonal-gradient PNG cover
// (required by SpinShare Symfony server to persist) via the serial WriteQueue.
func (c *Client) CreatePlaylist(ctx context.Context, title, description string) (PlaylistSummary, error) {
	title = strings.TrimSpace(title)
	description = strings.TrimSpace(description)
	if len(title) < 1 || len(title) > 64 {
		return PlaylistSummary{}, &UpstreamError{Code: "invalid_title", Message: "playlist title must be 1..64 characters"}
	}
	if len(description) > 512 {
		return PlaylistSummary{}, &UpstreamError{Code: "invalid_description", Message: "playlist description exceeds 512 characters"}
	}
	var created PlaylistSummary
	err := c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		before, err := c.ListMyPlaylists(qCtx)
		if err != nil {
			return err
		}
		beforeIDs := make(map[int64]bool, len(before))
		for _, p := range before {
			beforeIDs[p.ID] = true
		}

		_, _, formHTML, err := c.sess.DoRequest(qCtx, http.MethodGet, "/playlist/create", "", nil, 30*time.Second)
		if err != nil {
			return err
		}
		csrf := session.ExtractCSRFToken(formHTML)
		if csrf == "" {
			return &UpstreamError{Code: "csrf_missing", Message: "missing CSRF token on /playlist/create"}
		}

		pngBytes, err := generatePlaylistCoverPNG()
		if err != nil {
			return err
		}
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("form[title]", title)
		_ = mw.WriteField("form[description]", description)
		_ = mw.WriteField("form[save]", "")
		_ = mw.WriteField("form[_token]", csrf)
		partHdr := textproto.MIMEHeader{}
		partHdr.Set("Content-Disposition", `form-data; name="form[coverPath]"; filename="cover.png"`)
		partHdr.Set("Content-Type", "image/png")
		pw, err := mw.CreatePart(partHdr)
		if err != nil {
			return err
		}
		if _, err := pw.Write(pngBytes); err != nil {
			return err
		}
		if err := mw.Close(); err != nil {
			return err
		}

		if _, _, _, err := c.sess.DoRequest(qCtx, http.MethodPost, "/playlist/create", mw.FormDataContentType(), &body, 60*time.Second); err != nil {
			return err
		}

		after, err := c.ListMyPlaylists(qCtx)
		if err != nil {
			return err
		}
		var added []PlaylistSummary
		for _, p := range after {
			if !beforeIDs[p.ID] {
				added = append(added, p)
			}
		}
		if len(added) != 1 {
			return &UpstreamError{Code: "create_rejected", Message: "could not verify created playlist"}
		}
		created = added[0]
		return nil
	})
	return created, err
}

// DeletePlaylist deletes an owned playlist and verifies disappearance via the serial WriteQueue.
func (c *Client) DeletePlaylist(ctx context.Context, playlistID int64) error {
	if playlistID <= 0 {
		return &UpstreamError{Code: "invalid_playlist_id", Message: "invalid playlistId"}
	}
	return c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		before, err := c.ListMyPlaylists(qCtx)
		if err != nil {
			return err
		}
		found := false
		for _, p := range before {
			if p.ID == playlistID {
				found = true
				break
			}
		}
		if !found {
			return &UpstreamError{Code: "playlist_not_found", Message: "playlist not found in your account"}
		}
		if _, _, _, err := c.sess.DoRequest(qCtx, http.MethodGet, fmt.Sprintf("/playlist/%d/delete", playlistID), "", nil, 30*time.Second); err != nil {
			return err
		}
		after, err := c.ListMyPlaylists(qCtx)
		if err != nil {
			return err
		}
		for _, p := range after {
			if p.ID == playlistID {
				return &UpstreamError{Code: "delete_unverified", Message: "playlist still exists after delete"}
			}
		}
		return nil
	})
}

// RemoveSongFromPlaylist removes a single chart from a playlist using the zero-view-count route
// GET /playlist/{playlistId}/song/{songId}/delete and verifies via GetPlaylistDetail.
func (c *Client) RemoveSongFromPlaylist(ctx context.Context, playlistID, songID int64) error {
	if playlistID <= 0 || songID <= 0 {
		return &UpstreamError{Code: "invalid_request", Message: "invalid playlistId or songId"}
	}
	return c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		return c.removeSongLocked(qCtx, playlistID, songID)
	})
}

func (c *Client) removeSongLocked(ctx context.Context, playlistID, songID int64) error {
	if _, _, _, err := c.sess.DoRequest(ctx, http.MethodGet, fmt.Sprintf("/playlist/%d/song/%d/delete", playlistID, songID), "", nil, 30*time.Second); err != nil {
		return err
	}
	detail, err := c.GetPlaylistDetail(ctx, playlistID)
	if err != nil {
		return err
	}
	for _, sid := range detail.SongIDs {
		if sid == songID {
			return &UpstreamError{Code: "membership_unverified", Message: "song still present in playlist after removal"}
		}
	}
	return nil
}

// SetSongMembership synchronizes which of the user's playlists contain songID.
// When changes consist ONLY of removals (zero additions), uses the zero-view-count route
// GET /playlist/{id}/song/{songId}/delete without ever visiting /song/{songId}!
func (c *Client) SetSongMembership(ctx context.Context, songID int64, wantedIDs []int64) error {
	if songID <= 0 {
		return &UpstreamError{Code: "invalid_song_id", Message: "invalid songId"}
	}
	return c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		mine, err := c.ListMyPlaylists(qCtx)
		if err != nil {
			return err
		}
		knownByID := make(map[int64]PlaylistSummary, len(mine))
		for _, p := range mine {
			knownByID[p.ID] = p
		}
		wanted := make(map[int64]bool, len(wantedIDs))
		for _, id := range wantedIDs {
			if _, ok := knownByID[id]; !ok {
				return &UpstreamError{Code: "unknown_playlist", Message: "target playlist not owned by current user"}
			}
			wanted[id] = true
		}

		// Determine current membership across user's playlists via read-only public API.
		previous := make(map[int64]bool)
		for _, p := range mine {
			detail, err := c.GetPlaylistDetail(qCtx, p.ID)
			if err != nil {
				return err
			}
			for _, sid := range detail.SongIDs {
				if sid == songID {
					previous[p.ID] = true
					break
				}
			}
		}

		var toAdd, toRemove []int64
		for id := range wanted {
			if !previous[id] {
				toAdd = append(toAdd, id)
			}
		}
		for id := range previous {
			if !wanted[id] {
				toRemove = append(toRemove, id)
			}
		}
		if len(toAdd) == 0 && len(toRemove) == 0 {
			return nil
		}

		// Zero-view-count fast path for pure removal!
		if len(toAdd) == 0 {
			for _, pid := range toRemove {
				if err := c.removeSongLocked(qCtx, pid, songID); err != nil {
					return err
				}
			}
			return nil
		}

		// Additions require POST /song/{id} with checkbox indices matched by rendered title
		// (production /song/{id} lists checkboxes oldest-first, opposite of /api/user/{id}/playlists).
		_, _, pageHTML, err := c.sess.DoRequest(qCtx, http.MethodGet, fmt.Sprintf("/song/%d", songID), "", nil, 30*time.Second)
		if err != nil {
			return err
		}
		boxes := parsePlaylistCheckboxes(pageHTML)
		if len(boxes) == 0 {
			return &UpstreamError{Code: "membership_unverified", Message: "no playlist checkboxes found on song page"}
		}

		// Map each owned playlist ID -> checkbox index by exact title matching (handling oldest-first order).
		usedIdx := make(map[int]bool)
		form := url.Values{}
		form.Set("submitPlaylist", "1")
		for pid := range wanted {
			title := strings.TrimSpace(knownByID[pid].Title)
			matchedIdx := -1
			for _, cb := range boxes {
				if !usedIdx[cb.index] && strings.TrimSpace(cb.title) == title {
					matchedIdx = cb.index
					break
				}
			}
			if matchedIdx < 0 {
				return &UpstreamError{Code: "membership_unverified", Message: "could not match playlist checkbox on song page"}
			}
			usedIdx[matchedIdx] = true
			form.Set(fmt.Sprintf("playlist_%d", matchedIdx), "on")
		}

		if _, _, _, err := c.sess.DoRequest(qCtx, http.MethodPost, fmt.Sprintf("/song/%d", songID), "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), 30*time.Second); err != nil {
			return err
		}

		// Verify only changed playlists (previous ^ wanted).
		changed := append(toAdd, toRemove...)
		for _, pid := range changed {
			detail, err := c.GetPlaylistDetail(qCtx, pid)
			if err != nil {
				return err
			}
			present := false
			for _, sid := range detail.SongIDs {
				if sid == songID {
					present = true
					break
				}
			}
			if present != wanted[pid] {
				return &UpstreamError{Code: "membership_unverified", Message: "playlist membership verification failed"}
			}
		}
		return nil
	})
}

type playlistCheckbox struct {
	index int
	title string
}

func parsePlaylistCheckboxes(rawHTML []byte) []playlistCheckbox {
	doc, err := html.Parse(bytes.NewReader(rawHTML))
	if err != nil {
		return nil
	}
	var out []playlistCheckbox
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "label" {
			idx := -1
			var spanText string
			var scan func(*html.Node)
			scan = func(cur *html.Node) {
				if cur.Type == html.ElementNode && cur.Data == "input" {
					var typ, name string
					for _, a := range cur.Attr {
						if a.Key == "type" {
							typ = strings.ToLower(a.Val)
						} else if a.Key == "name" {
							name = a.Val
						}
					}
					if typ == "checkbox" {
						if m := rePlaylistInput.FindStringSubmatch(name); m != nil {
							if v, err := strconv.Atoi(m[1]); err == nil {
								idx = v
							}
						}
					}
				} else if cur.Type == html.ElementNode && cur.Data == "span" && spanText == "" {
					spanText = strings.TrimSpace(collectNodeText(cur))
				}
				for ch := cur.FirstChild; ch != nil; ch = ch.NextSibling {
					scan(ch)
				}
			}
			scan(n)
			if idx >= 0 && spanText != "" {
				out = append(out, playlistCheckbox{index: idx, title: spanText})
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)
	return out
}

// PostReview publishes a user review on songID via WriteQueue and verifies persistence.
func (c *Client) PostReview(ctx context.Context, songID int64, recommended bool, comment string) (ReviewItem, error) {
	if songID <= 0 {
		return ReviewItem{}, &UpstreamError{Code: "invalid_song_id", Message: "invalid songId"}
	}
	comment = strings.TrimSpace(comment)
	if len(comment) < 1 || len(comment) > 2000 {
		return ReviewItem{}, &UpstreamError{Code: "invalid_comment", Message: "comment must be 1..2000 characters"}
	}
	var created ReviewItem
	err := c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		ident, err := c.sess.CurrentIdentity()
		if err != nil {
			return err
		}
		before, err := c.GetSongReviews(qCtx, songID)
		if err != nil {
			return err
		}
		beforeIDs := make(map[int64]bool)
		for _, r := range before.Reviews {
			if r.UserID == ident.UserID {
				beforeIDs[r.ID] = true
			}
		}

		reviewPath := fmt.Sprintf("/song/%d?tab=reviews&action=add", songID)
		// Warm the review form route first (matching SpinShare's web flow and verifying
		// live session status via <aside> before submitting the form).
		if _, _, _, err := c.sess.DoRequest(qCtx, http.MethodGet, reviewPath, "", nil, 30*time.Second); err != nil {
			return err
		}

		recVal := "no"
		if recommended {
			recVal = "yes"
		}
		form := url.Values{}
		form.Set("reviewRecommended", recVal)
		form.Set("reviewComment", comment)
		form.Set("submitReview", "Submit")

		if _, _, _, err := c.sess.DoRequest(qCtx, http.MethodPost, reviewPath, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), 30*time.Second); err != nil {
			return err
		}

		after, err := c.GetSongReviews(qCtx, songID)
		if err != nil {
			return err
		}
		var added []ReviewItem
		for _, r := range after.Reviews {
			if r.UserID == ident.UserID && !beforeIDs[r.ID] {
				added = append(added, r)
			}
		}
		if len(added) != 1 {
			return &UpstreamError{Code: "post_unverified", Message: "could not verify published review"}
		}
		created = added[0]
		return nil
	})
	return created, err
}

// DeleteReview deletes a specific review by exact reviewID, checking exact ownership before
// and exact disappearance after (supports multiple reviews by the same user on one chart).
func (c *Client) DeleteReview(ctx context.Context, songID, reviewID int64) error {
	if songID <= 0 || reviewID <= 0 {
		return &UpstreamError{Code: "invalid_request", Message: "invalid songId or reviewId"}
	}
	return c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		ident, err := c.sess.CurrentIdentity()
		if err != nil {
			return err
		}
		before, err := c.GetSongReviews(qCtx, songID)
		if err != nil {
			return err
		}
		owned := false
		for _, r := range before.Reviews {
			if r.ID == reviewID && r.UserID == ident.UserID {
				owned = true
				break
			}
		}
		if !owned {
			return &UpstreamError{Code: "review_not_found", Message: "target review not owned by current user"}
		}

		if _, _, _, err := c.sess.DoRequest(qCtx, http.MethodGet, fmt.Sprintf("/song/%d/review/%d/delete", songID, reviewID), "", nil, 30*time.Second); err != nil {
			return err
		}

		after, err := c.GetSongReviews(qCtx, songID)
		if err != nil {
			return err
		}
		for _, r := range after.Reviews {
			if r.ID == reviewID {
				return &UpstreamError{Code: "delete_unverified", Message: "review still present after delete"}
			}
		}
		return nil
	})
}

// FetchNotifications reads unread notifications from GET / (called ONLY on explicit user open).
func (c *Client) FetchNotifications(ctx context.Context) (NotificationsResponse, error) {
	_, _, rawHTML, err := c.sess.DoRequest(ctx, http.MethodGet, "/", "", nil, 30*time.Second)
	if err != nil {
		return NotificationsResponse{}, err
	}
	items := parseNotificationsHTML(rawHTML)
	return NotificationsResponse{Notifications: items, Unread: len(items)}, nil
}

// ClearNotification clears one notification via WriteQueue and verifies disappearance.
func (c *Client) ClearNotification(ctx context.Context, notifID int64) (int, error) {
	if notifID <= 0 {
		return 0, &UpstreamError{Code: "invalid_notification_id", Message: "invalid notificationId"}
	}
	var unread int
	err := c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		path := fmt.Sprintf("/notification/clear/%d?returnUrl=%s", notifID, url.QueryEscape(ReturnURL))
		_, _, body, err := c.sess.DoRequest(qCtx, http.MethodGet, path, "", nil, 30*time.Second)
		if err != nil {
			return err
		}
		items := parseNotificationsHTML(body)
		for _, item := range items {
			if item.ID == notifID {
				return &UpstreamError{Code: "clear_unverified", Message: "notification still present after clear"}
			}
		}
		unread = len(items)
		return nil
	})
	return unread, err
}

// ClearAllNotifications clears all notifications via WriteQueue and verifies empty list.
func (c *Client) ClearAllNotifications(ctx context.Context) (int, error) {
	err := c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		path := "/notification/clearAll?returnUrl=" + url.QueryEscape(ReturnURL)
		_, _, body, err := c.sess.DoRequest(qCtx, http.MethodGet, path, "", nil, 30*time.Second)
		if err != nil {
			return err
		}
		items := parseNotificationsHTML(body)
		if len(items) != 0 {
			return &UpstreamError{Code: "clear_unverified", Message: "notifications remained after clearAll"}
		}
		return nil
	})
	return 0, err
}

func parseNotificationsHTML(rawHTML []byte) []NotificationItem {
	doc, err := html.Parse(bytes.NewReader(rawHTML))
	if err != nil {
		return []NotificationItem{}
	}
	out := []NotificationItem{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" && hasClass(n, "notification-item") {
			href := getAttr(n, "href")
			if m := reNotifClearHref.FindStringSubmatch(href); m != nil {
				if id, err := strconv.ParseInt(m[1], 10, 64); err == nil && id > 0 {
					var iconPtr *string
					var text string
					var scan func(*html.Node)
					scan = func(cur *html.Node) {
						if cur.Type == html.ElementNode && cur.Data == "div" {
							if hasClass(cur, "cover") && iconPtr == nil {
								style := getAttr(cur, "style")
								if sm := reCSSURL.FindStringSubmatch(style); sm != nil {
									u := strings.TrimSpace(sm[1])
									if u != "" {
										iconPtr = &u
									}
								}
							}
							if hasClass(cur, "notification-text") && text == "" {
								text = strings.TrimSpace(reLeadingWhitespace.ReplaceAllString(collectNodeText(cur), " "))
							}
						}
						for ch := cur.FirstChild; ch != nil; ch = ch.NextSibling {
							scan(ch)
						}
					}
					scan(n)
					if text != "" {
						out = append(out, NotificationItem{ID: id, Icon: iconPtr, Text: text})
					}
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)
	return out
}

// RegisterPickedZip validates a native-dialog-selected .zip path via fsguard (rejecting UNC,
// reparse points, hard links, oversized or non-ZIP files) and returns an opaque handle token.
func (c *Client) RegisterPickedZip(path string) (PickedFileHandle, error) {
	dir := filepath.Dir(path)
	if _, err := fsguard.ValidateDirectorySyntax(dir); err != nil {
		return PickedFileHandle{}, &UpstreamError{Code: "invalid_backup", Message: "selected ZIP path is unsafe", Cause: err}
	}
	if err := fsguard.ValidateDirectory(dir); err != nil {
		return PickedFileHandle{}, &UpstreamError{Code: "invalid_backup", Message: "selected ZIP directory is unsafe", Cause: err}
	}
	if !strings.EqualFold(filepath.Ext(path), ".zip") {
		return PickedFileHandle{}, &UpstreamError{Code: "invalid_backup", Message: "selected file must be a .zip archive"}
	}
	f, info, err := fsguard.OpenSafeRegularFile(path)
	if err != nil {
		return PickedFileHandle{}, &UpstreamError{Code: "invalid_backup", Message: "cannot safely open selected ZIP", Cause: err}
	}
	size := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	_ = f.Close()
	if size <= 0 || size > MaxUploadZipBytes {
		return PickedFileHandle{}, &UpstreamError{Code: "invalid_backup", Message: "ZIP file must be between 1 byte and 512 MiB"}
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return PickedFileHandle{}, &UpstreamError{Code: "invalid_backup", Message: "selected file is not a valid ZIP archive", Cause: err}
	}
	_ = zr.Close()

	tok, err := fsguard.RandomHex(16)
	if err != nil {
		return PickedFileHandle{}, err
	}
	base := filepath.Base(path)
	c.pickMu.Lock()
	// Prune stale tokens older than 30 minutes.
	cutoff := time.Now().Add(-30 * time.Minute)
	for k, v := range c.picked {
		if v.createdAt.Before(cutoff) {
			delete(c.picked, k)
		}
	}
	c.picked[tok] = pickedEntry{path: path, fileName: base, size: size, createdAt: time.Now()}
	c.pickMu.Unlock()

	return PickedFileHandle{Token: tok, FileName: base, Size: size}, nil
}

// GetUploadOptions parses <select name="form[dlc]"> and <select name="form[publicationStatus]">
// from GET /upload using golang.org/x/net/html (no fragile regex).
func (c *Client) GetUploadOptions(ctx context.Context) (UploadOptions, error) {
	_, _, rawHTML, err := c.sess.DoRequest(ctx, http.MethodGet, "/upload", "", nil, 30*time.Second)
	if err != nil {
		return UploadOptions{}, err
	}
	return parseUploadOptionsHTML(rawHTML), nil
}

func parseUploadOptionsHTML(rawHTML []byte) UploadOptions {
	opts := UploadOptions{
		DLC:         []SelectOption{},
		Publication: []SelectOption{},
	}
	doc, err := html.Parse(bytes.NewReader(rawHTML))
	if err != nil {
		return opts
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "select" {
			name := getAttr(n, "name")
			if name == "form[dlc]" || name == "form[publicationStatus]" {
				var parsed []SelectOption
				for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
					if ch.Type == html.ElementNode && ch.Data == "option" {
						vStr := getAttr(ch, "value")
						v, err := strconv.Atoi(strings.TrimSpace(vStr))
						if err != nil {
							continue
						}
						lbl := strings.TrimSpace(collectNodeText(ch))
						parsed = append(parsed, SelectOption{Value: v, Label: lbl})
					}
				}
				if name == "form[dlc]" {
					opts.DLC = parsed
				} else {
					opts.Publication = parsed
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)
	return opts
}

// UploadChart streams a picker-registered ZIP file via io.Pipe + multipart.Writer
// (constant RAM < 16 MiB) through the serial WriteQueue with a 600s unified timeout.
func (c *Client) UploadChart(ctx context.Context, req UploadRequest) (int64, error) {
	desc := strings.TrimSpace(req.Description)
	tags := strings.TrimSpace(req.Tags)
	if len(desc) > 4000 {
		return 0, &UpstreamError{Code: "invalid_description", Message: "description exceeds 4000 chars"}
	}
	if len(tags) > 200 {
		return 0, &UpstreamError{Code: "invalid_tags", Message: "tags exceed 200 chars"}
	}
	if req.DLC < 0 || req.DLC > 3 {
		return 0, &UpstreamError{Code: "invalid_dlc", Message: "invalid DLC option"}
	}
	if req.PublicationStatus < 0 || req.PublicationStatus > 2 {
		return 0, &UpstreamError{Code: "invalid_publication", Message: "invalid publication status"}
	}

	c.pickMu.Lock()
	picked, ok := c.picked[req.FileToken]
	if ok && time.Since(picked.createdAt) > 30*time.Minute {
		delete(c.picked, req.FileToken)
		ok = false
	}
	c.pickMu.Unlock()
	if !ok {
		return 0, &UpstreamError{Code: "invalid_backup", Message: "selected ZIP handle expired or invalid"}
	}

	var newSongID int64
	err := c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		ident, err := c.sess.CurrentIdentity()
		if err != nil {
			return err
		}
		beforeIDs, err := c.listUserChartIDs(qCtx, ident.UserID)
		if err != nil {
			return err
		}

		_, _, formHTML, err := c.sess.DoRequest(qCtx, http.MethodGet, "/upload", "", nil, 30*time.Second)
		if err != nil {
			return err
		}
		csrf := session.ExtractCSRFToken(formHTML)
		if csrf == "" {
			return &UpstreamError{Code: "csrf_missing", Message: "missing CSRF token on /upload"}
		}

		// Re-verify parent directory and re-open regular file safely right before streaming.
		if err := fsguard.ValidateDirectory(filepath.Dir(picked.path)); err != nil {
			return &UpstreamError{Code: "invalid_backup", Message: "selected ZIP parent directory is unsafe", Cause: err}
		}
		f, info, err := fsguard.OpenSafeRegularFile(picked.path)
		if err != nil {
			return &UpstreamError{Code: "invalid_backup", Message: "cannot reopen selected ZIP", Cause: err}
		}
		size := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
		if size <= 0 || size > MaxUploadZipBytes {
			_ = f.Close()
			return &UpstreamError{Code: "invalid_backup", Message: "ZIP size out of bounds"}
		}

		pr, pw := io.Pipe()
		mw := multipart.NewWriter(pw)
		contentType := mw.FormDataContentType()

		go func() {
			defer f.Close()
			var pipeErr error
			defer func() {
				if pipeErr != nil {
					_ = pw.CloseWithError(pipeErr)
				} else {
					_ = pw.Close()
				}
			}()
			if pipeErr = mw.WriteField("form[tags]", tags); pipeErr != nil {
				return
			}
			if pipeErr = mw.WriteField("form[description]", desc); pipeErr != nil {
				return
			}
			if pipeErr = mw.WriteField("form[dlc]", strconv.Itoa(req.DLC)); pipeErr != nil {
				return
			}
			if pipeErr = mw.WriteField("form[publicationStatus]", strconv.Itoa(req.PublicationStatus)); pipeErr != nil {
				return
			}
			explicitVal := ""
			if req.IsExplicit {
				explicitVal = "1"
			}
			if pipeErr = mw.WriteField("form[isExplicit]", explicitVal); pipeErr != nil {
				return
			}
			if pipeErr = mw.WriteField("form[save]", ""); pipeErr != nil {
				return
			}
			if pipeErr = mw.WriteField("form[_token]", csrf); pipeErr != nil {
				return
			}
			hdr := textproto.MIMEHeader{}
			safeName := strings.ReplaceAll(picked.fileName, `"`, "")
			hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="form[backupPath]"; filename="%s"`, safeName))
			hdr.Set("Content-Type", "application/zip")
			part, err := mw.CreatePart(hdr)
			if err != nil {
				pipeErr = err
				return
			}
			buf := make([]byte, 256*1024)
			if _, err := io.CopyBuffer(part, io.LimitReader(f, MaxUploadZipBytes), buf); err != nil {
				pipeErr = err
				return
			}
			pipeErr = mw.Close()
		}()

		if _, _, _, err := c.sess.DoRequest(qCtx, http.MethodPost, "/upload", contentType, pr, UploadTimeout); err != nil {
			_ = pr.Close()
			return err
		}

		afterIDs, err := c.listUserChartIDs(qCtx, ident.UserID)
		if err != nil {
			return err
		}
		var added []int64
		for id := range afterIDs {
			if !beforeIDs[id] {
				added = append(added, id)
			}
		}
		if len(added) != 1 {
			return &UpstreamError{Code: "upload_rejected", Message: "could not verify uploaded chart"}
		}
		newSongID = added[0]
		return nil
	})
	return newSongID, err
}

// UpdateChart updates metadata for an owned chart via POST /song/{id}/update.
func (c *Client) UpdateChart(ctx context.Context, req UpdateChartRequest) error {
	if req.SongID <= 0 {
		return &UpstreamError{Code: "invalid_song_id", Message: "invalid songId"}
	}
	desc := strings.TrimSpace(req.Description)
	tags := strings.TrimSpace(req.Tags)
	if len(desc) > 4000 {
		return &UpstreamError{Code: "invalid_description", Message: "description exceeds 4000 chars"}
	}
	if len(tags) > 200 {
		return &UpstreamError{Code: "invalid_tags", Message: "tags exceed 200 chars"}
	}
	if req.DLC < 0 || req.DLC > 3 {
		return &UpstreamError{Code: "invalid_dlc", Message: "invalid DLC"}
	}
	if req.PublicationStatus < 0 || req.PublicationStatus > 2 {
		return &UpstreamError{Code: "invalid_publication", Message: "invalid publication status"}
	}

	return c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		ident, err := c.sess.CurrentIdentity()
		if err != nil {
			return err
		}
		owned, err := c.listUserChartIDs(qCtx, ident.UserID)
		if err != nil {
			return err
		}
		if !owned[req.SongID] {
			return &UpstreamError{Code: "chart_not_found", Message: "chart not owned by current user"}
		}
		updatePath := fmt.Sprintf("/song/%d/update", req.SongID)
		_, _, formHTML, err := c.sess.DoRequest(qCtx, http.MethodGet, updatePath, "", nil, 30*time.Second)
		if err != nil {
			return err
		}
		csrf := session.ExtractCSRFToken(formHTML)
		if csrf == "" {
			return &UpstreamError{Code: "csrf_missing", Message: "missing CSRF token on chart update"}
		}
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("form[tags]", tags)
		_ = mw.WriteField("form[description]", desc)
		_ = mw.WriteField("form[dlc]", strconv.Itoa(req.DLC))
		_ = mw.WriteField("form[publicationStatus]", strconv.Itoa(req.PublicationStatus))
		explicitVal := ""
		if req.IsExplicit {
			explicitVal = "1"
		}
		_ = mw.WriteField("form[isExplicit]", explicitVal)
		_ = mw.WriteField("form[save]", "")
		_ = mw.WriteField("form[_token]", csrf)
		_ = mw.Close()

		_, finalURL, _, err := c.sess.DoRequest(qCtx, http.MethodPost, updatePath, mw.FormDataContentType(), &body, UpdateTimeout)
		if err != nil {
			return err
		}
		reUpdated := regexp.MustCompile(fmt.Sprintf(`/song/%d(?:[/?#]|$)`, req.SongID))
		if finalURL == nil || !reUpdated.MatchString(finalURL.Path) {
			return &UpstreamError{Code: "update_rejected", Message: "chart update did not redirect to song page"}
		}
		return nil
	})
}

// DeleteOwnChart deletes an owned chart on SpinShare via GET /song/{id}/delete and verifies removal.
func (c *Client) DeleteOwnChart(ctx context.Context, songID int64) error {
	if songID <= 0 {
		return &UpstreamError{Code: "invalid_song_id", Message: "invalid songId"}
	}
	return c.sess.WriteQueue().Do(ctx, func(qCtx context.Context) error {
		ident, err := c.sess.CurrentIdentity()
		if err != nil {
			return err
		}
		before, err := c.listUserChartIDs(qCtx, ident.UserID)
		if err != nil {
			return err
		}
		if !before[songID] {
			return &UpstreamError{Code: "chart_not_found", Message: "chart not owned by current user"}
		}
		if _, _, _, err := c.sess.DoRequest(qCtx, http.MethodGet, fmt.Sprintf("/song/%d/delete", songID), "", nil, 30*time.Second); err != nil {
			return err
		}
		after, err := c.listUserChartIDs(qCtx, ident.UserID)
		if err != nil {
			return err
		}
		if after[songID] {
			return &UpstreamError{Code: "delete_unverified", Message: "chart still exists after delete"}
		}
		return nil
	})
}

func (c *Client) listUserChartIDs(ctx context.Context, userID int64) (map[int64]bool, error) {
	data, err := c.PublicAPIJSON(ctx, http.MethodGet, fmt.Sprintf("/api/user/%d/charts", userID), nil)
	if err != nil {
		return nil, err
	}
	var charts []struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(data, &charts); err != nil {
		return nil, err
	}
	out := make(map[int64]bool, len(charts))
	for _, ch := range charts {
		if ch.ID > 0 {
			out[ch.ID] = true
		}
	}
	return out, nil
}

func generatePlaylistCoverPNG() ([]byte, error) {
	const size = 512
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	// Diagonal linear gradient from (16,17,20) to (235,91,161) matching SpinShare Browser palette.
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			t := float64(x+y) / float64(2*size)
			r := uint8(16 + t*(235-16))
			g := uint8(17 + t*(91-17))
			b := uint8(20 + t*(161-20))
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func hasClass(n *html.Node, cls string) bool {
	for _, field := range strings.Fields(getAttr(n, "class")) {
		if field == cls {
			return true
		}
	}
	return false
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func collectNodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for ch := cur.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(n)
	return b.String()
}
