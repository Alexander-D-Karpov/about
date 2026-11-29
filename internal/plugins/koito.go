package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// musicSource keeps the presentation and the existing last-good caches shared
// between Last.fm and the self-hosted Koito backend.
type musicSource interface {
	RecentTracks(context.Context, string, int) ([]MusicTrack, error)
	RecentTracksFrom(context.Context, string, int64, int) ([]windowedTrack, error)
	RecentTracksWindow(context.Context, string, int64, int64, int) ([]windowedTrack, error)
	ScrobbleCountWindow(context.Context, string, int64, int64) (int, error)
	UserInfo(context.Context, string) (*MusicUser, error)
	LovedTracks(context.Context, string, int) ([]LastFMLovedTrack, error)
	TopArtistsAll(context.Context, string, string, int, int) ([]topItem, error)
	TopAlbums(context.Context, string, string, int) ([]topItem, error)
	TopCounts(context.Context, string, string) (int, int, int, int)
	TopTags(context.Context, []topItem, int, *ArtistTagCache) []tagItem
}

type KoitoClient struct {
	base       string
	client     *http.Client
	legacy     *LastFMClient // Koito has no loved-tracks or artist-genre API.
	metadataMu sync.RWMutex
	metadata   map[int]koitoMetadata
}

type koitoMetadata struct {
	album string
	image koitoImage
	at    time.Time
}

func NewKoitoClient(base, lastFMKey string) *KoitoClient {
	return &KoitoClient{
		base: strings.TrimRight(base, "/"),
		client: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, MaxIdleConns: 16, MaxIdleConnsPerHost: 8, IdleConnTimeout: 60 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		legacy:   NewLastFMClient(lastFMKey),
		metadata: make(map[int]koitoMetadata),
	}
}

func (c *KoitoClient) get(ctx context.Context, path string, q url.Values, out interface{}) error {
	u := c.base + "/apis/web/v1/" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "AboutPage/1.0 (about.akarpov.ru)")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("koito %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("koito %s: HTTP %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("koito %s: %w", path, err)
	}
	return nil
}

type koitoImage struct {
	Medium string `json:"medium"`
	Large  string `json:"large"`
}

type koitoArtist struct {
	Name string `json:"name"`
}

type koitoTrack struct {
	ID      int           `json:"id"`
	Title   string        `json:"title"`
	Artists []koitoArtist `json:"artists"`
	Image   koitoImage    `json:"image"`
	AlbumID int           `json:"album_id"`
	Album   struct {
		Title string `json:"title"`
	} `json:"album"`
}

type koitoListen struct {
	Time  time.Time  `json:"time"`
	Track koitoTrack `json:"track"`
}

type koitoListens struct {
	Items       []koitoListen `json:"items"`
	Total       int           `json:"total_record_count"`
	HasNext     bool          `json:"has_next_page"`
	CurrentPage int           `json:"current_page"`
}

var koitoImagePath = regexp.MustCompile(`^/image/[0-9a-fA-F-]{36}/(?:64x64|128x128|300x300|640x640|1000x1000)\.webp$`)

func koitoPublicImage(image koitoImage) string {
	p := image.Medium
	if p == "" {
		p = image.Large
	}
	if strings.Contains(p, "00000000-0000-0000-0000-000000000000") || !koitoImagePath.MatchString(p) {
		return ""
	}
	return "/api/music/koito-image" + p
}

func koitoArtistName(artists []koitoArtist) string {
	names := make([]string, 0, len(artists))
	for _, a := range artists {
		if name := strings.TrimSpace(a.Name); name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

func (t koitoTrack) musicTrack(when time.Time, playing bool) MusicTrack {
	var out MusicTrack
	out.Name, out.Artist.Text, out.Album.Text = t.Title, koitoArtistName(t.Artists), t.Album.Title
	if playing {
		out.Attr.NowPlaying = "true"
	} else if !when.IsZero() {
		out.Date.Uts = strconv.FormatInt(when.Unix(), 10)
	}
	if t.ID > 0 {
		out.URL = fmt.Sprintf("https://scrobble.home.akarpov.ru/track/%d", t.ID)
	}
	if img := koitoPublicImage(t.Image); img != "" {
		out.Image = append(out.Image, struct {
			Text string `json:"#text"`
			Size string `json:"size"`
		}{Text: img, Size: "large"})
	}
	return out
}

// Listen rows intentionally omit album metadata. Resolve it only for the
// handful of visible tracks, with a bounded cache and without delaying polling
// indefinitely when Koito is busy.
func (c *KoitoClient) enrichRecent(ctx context.Context, tracks []koitoTrack) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range tracks {
		if tracks[i].ID <= 0 {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			id := tracks[i].ID
			c.metadataMu.RLock()
			cached, ok := c.metadata[id]
			c.metadataMu.RUnlock()
			if !ok || time.Since(cached.at) > time.Hour {
				var detail koitoTrack
				if err := c.get(ctx, fmt.Sprintf("track/%d", id), nil, &detail); err != nil {
					return
				}
				cached = koitoMetadata{image: detail.Image, at: time.Now()}
				if detail.AlbumID > 0 {
					var album struct {
						Title string     `json:"title"`
						Image koitoImage `json:"image"`
					}
					if c.get(ctx, fmt.Sprintf("album/%d", detail.AlbumID), nil, &album) == nil {
						cached.album = album.Title
						if koitoPublicImage(cached.image) == "" {
							cached.image = album.Image
						}
					}
				}
				c.metadataMu.Lock()
				if len(c.metadata) >= 1024 {
					for key := range c.metadata {
						delete(c.metadata, key)
						break
					}
				}
				c.metadata[id] = cached
				c.metadataMu.Unlock()
			}
			tracks[i].Album.Title = cached.album
			if koitoPublicImage(tracks[i].Image) == "" {
				tracks[i].Image = cached.image
			}
		}(i)
	}
	wg.Wait()
}

func (c *KoitoClient) RecentTracks(ctx context.Context, _ string, limit int) ([]MusicTrack, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 500 {
		limit = 500
	}
	var now struct {
		Playing bool       `json:"currently_playing"`
		Track   koitoTrack `json:"track"`
	}
	if err := c.get(ctx, "now-playing", nil, &now); err != nil {
		return nil, err
	}
	var recent koitoListens
	q := url.Values{"period": {"all_time"}, "limit": {strconv.Itoa(limit)}}
	if err := c.get(ctx, "listens", q, &recent); err != nil {
		return nil, err
	}
	visible := make([]koitoTrack, 0, len(recent.Items)+1)
	if now.Playing && now.Track.Title != "" {
		visible = append(visible, now.Track)
	}
	for _, l := range recent.Items {
		if len(visible) >= limit {
			break
		}
		visible = append(visible, l.Track)
	}
	c.enrichRecent(ctx, visible)
	tracks := make([]MusicTrack, 0, len(visible))
	start := 0
	if now.Playing && now.Track.Title != "" {
		tracks = append(tracks, visible[0].musicTrack(time.Time{}, true))
		start = 1
	}
	for i := start; i < len(visible); i++ {
		tracks = append(tracks, visible[i].musicTrack(recent.Items[i-start].Time, false))
	}
	return tracks, nil
}

func (c *KoitoClient) RecentTracksFrom(ctx context.Context, user string, from int64, pages int) ([]windowedTrack, error) {
	return c.RecentTracksWindow(ctx, user, from, time.Now().Unix(), pages)
}

func (c *KoitoClient) RecentTracksWindow(ctx context.Context, _ string, from, to int64, maxPages int) ([]windowedTrack, error) {
	if maxPages <= 0 {
		maxPages = 20
	}
	var out []windowedTrack
	for page := 1; page <= maxPages; page++ {
		q := url.Values{"from": {strconv.FormatInt(from, 10)}, "to": {strconv.FormatInt(to, 10)}, "limit": {"500"}, "page": {strconv.Itoa(page)}}
		var resp koitoListens
		if err := c.get(ctx, "listens", q, &resp); err != nil {
			return out, err
		}
		for _, l := range resp.Items {
			out = append(out, windowedTrack{artist: koitoArtistName(l.Track.Artists), name: l.Track.Title, album: l.Track.Album.Title, uts: l.Time.Unix()})
		}
		if !resp.HasNext || len(resp.Items) == 0 {
			break
		}
	}
	return out, nil
}

func (c *KoitoClient) ScrobbleCountWindow(ctx context.Context, _ string, from, to int64) (int, error) {
	q := url.Values{"from": {strconv.FormatInt(from, 10)}, "to": {strconv.FormatInt(to, 10)}, "limit": {"1"}}
	var resp koitoListens
	err := c.get(ctx, "listens", q, &resp)
	return resp.Total, err
}

func koitoPeriod(period string) url.Values {
	now := time.Now()
	var from time.Time
	switch period {
	case "7day":
		from = now.AddDate(0, 0, -7)
	case "1month":
		from = now.AddDate(0, -1, 0)
	case "3month":
		from = now.AddDate(0, -3, 0)
	case "6month":
		from = now.AddDate(0, -6, 0)
	case "12month":
		from = now.AddDate(-1, 0, 0)
	default:
		return url.Values{"period": {"all_time"}}
	}
	return url.Values{"from": {strconv.FormatInt(from.Unix(), 10)}, "to": {strconv.FormatInt(now.Unix(), 10)}}
}

func (c *KoitoClient) UserInfo(ctx context.Context, username string) (*MusicUser, error) {
	var stats struct {
		ListenCount int `json:"listen_count"`
	}
	if err := c.get(ctx, "stats", koitoPeriod("overall"), &stats); err != nil {
		return nil, err
	}
	return &MusicUser{Name: username, PlayCount: strconv.Itoa(stats.ListenCount)}, nil
}

func (c *KoitoClient) LovedTracks(ctx context.Context, username string, pages int) ([]LastFMLovedTrack, error) {
	if !c.legacy.Enabled() {
		return nil, fmt.Errorf("Koito does not provide loved tracks")
	}
	return c.legacy.LovedTracks(ctx, username, pages)
}

func (c *KoitoClient) TopCounts(ctx context.Context, _ string, period string) (int, int, int, int) {
	n, t, a, r, _ := c.counts(ctx, period)
	return n, t, a, r
}

func (c *KoitoClient) counts(ctx context.Context, period string) (int, int, int, int, error) {
	return c.countsQuery(ctx, koitoPeriod(period))
}

func (c *KoitoClient) countsQuery(ctx context.Context, q url.Values) (int, int, int, int, error) {
	var s struct {
		Listens int `json:"listen_count"`
		Tracks  int `json:"track_count"`
		Albums  int `json:"album_count"`
		Artists int `json:"artist_count"`
	}
	if err := c.get(ctx, "stats", q, &s); err != nil {
		return 0, 0, 0, 0, err
	}
	return s.Listens, s.Tracks, s.Albums, s.Artists, nil
}

func (c *KoitoClient) countsWindow(ctx context.Context, from, to int64) (int, int, int, int, error) {
	return c.countsQuery(ctx, url.Values{"from": {strconv.FormatInt(from, 10)}, "to": {strconv.FormatInt(to, 10)}})
}

type koitoTopItem struct {
	Name        string        `json:"name"`
	Title       string        `json:"title"`
	Artists     []koitoArtist `json:"artists"`
	Image       koitoImage    `json:"image"`
	ListenCount int           `json:"listen_count"`
}

func (c *KoitoClient) top(ctx context.Context, path, period string, maxPages, limit int) ([]topItem, error) {
	if maxPages <= 0 {
		maxPages = 1
	}
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	var items []topItem
	for page := 1; page <= maxPages; page++ {
		q := koitoPeriod(period)
		q.Set("limit", strconv.Itoa(limit))
		q.Set("page", strconv.Itoa(page))
		var resp struct {
			Items []struct {
				Item koitoTopItem `json:"item"`
			} `json:"items"`
			HasNext bool `json:"has_next_page"`
		}
		if err := c.get(ctx, "top/"+path, q, &resp); err != nil {
			return items, err
		}
		for _, r := range resp.Items {
			item := r.Item
			name := item.Name
			if name == "" {
				name = item.Title
			}
			items = append(items, topItem{Name: name, Artist: koitoArtistName(item.Artists), Plays: item.ListenCount, Image: koitoPublicImage(item.Image)})
		}
		if !resp.HasNext || len(resp.Items) == 0 {
			break
		}
	}
	return items, nil
}

func (c *KoitoClient) TopArtistsAll(ctx context.Context, _ string, period string, pages, limit int) ([]topItem, error) {
	return c.top(ctx, "artists", period, pages, limit)
}

func (c *KoitoClient) TopAlbums(ctx context.Context, _ string, period string, limit int) ([]topItem, error) {
	return c.top(ctx, "albums", period, 1, limit)
}

func (c *KoitoClient) TopTags(ctx context.Context, artists []topItem, limit int, cache *ArtistTagCache) []tagItem {
	return c.legacy.TopTags(ctx, artists, limit, cache)
}

// HandleKoitoImage exposes only validated image paths, never the Koito API or
// arbitrary upstream URLs. The home service itself remains private.
func (p *MusicPlugin) HandleKoitoImage(w http.ResponseWriter, r *http.Request) {
	c, ok := p.lastfm.(*KoitoClient)
	path := strings.TrimPrefix(r.URL.Path, "/api/music/koito-image")
	if !ok || !koitoImagePath.MatchString(path) {
		http.NotFound(w, r)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, c.base+path, nil)
	if err != nil {
		http.Error(w, "image unavailable", http.StatusBadGateway)
		return
	}
	resp, err := c.client.Do(req)
	if err != nil {
		http.Error(w, "image unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 8<<20))
}
