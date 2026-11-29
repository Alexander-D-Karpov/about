package plugins

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestKoitoSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/web/v1/now-playing":
			fmt.Fprint(w, `{"currently_playing":true,"track":{"id":12,"title":"Now","artists":[{"name":"Artist"}]}}`)
		case "/apis/web/v1/listens":
			if r.URL.Query().Get("limit") == "1" {
				fmt.Fprint(w, `{"total_record_count":42}`)
			} else {
				fmt.Fprint(w, `{"items":[{"time":"2026-11-27T21:35:58Z","track":{"id":2,"title":"Recent","artists":[{"name":"Artist"}],"image":{"medium":"/image/2596e911-d169-4324-8d58-cffae7387ba3/300x300.webp"}}}],"total_record_count":1,"has_next_page":false}`)
			}
		case "/apis/web/v1/stats":
			if r.URL.Query().Get("period") != "all_time" {
				t.Error("all-time stats must use period=all_time")
			}
			fmt.Fprint(w, `{"listen_count":42,"track_count":12,"album_count":5,"artist_count":3}`)
		case "/apis/web/v1/top/artists":
			fmt.Fprint(w, `{"items":[{"item":{"name":"Artist","listen_count":20}}],"has_next_page":false}`)
		case "/apis/web/v1/top/albums":
			fmt.Fprint(w, `{"items":[{"item":{"title":"Album","artists":[{"name":"Artist"}],"listen_count":10}}],"has_next_page":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewKoitoClient(srv.URL, "")
	tracks, err := c.RecentTracks(context.Background(), "user", 10)
	if err != nil || len(tracks) != 2 || tracks[0].Attr.NowPlaying != "true" || tracks[1].Name != "Recent" || !strings.HasPrefix(tracks[1].Image[0].Text, "/api/music/koito-image/") {
		t.Fatalf("recent tracks = %+v, %v", tracks, err)
	}
	window, err := c.RecentTracksWindow(context.Background(), "user", 1, time.Now().Unix(), 2)
	if err != nil || len(window) != 1 || window[0].uts != 1795815358 {
		t.Fatalf("window = %+v, %v", window, err)
	}
	if count, err := c.ScrobbleCountWindow(context.Background(), "user", 1, 2); err != nil || count != 42 {
		t.Fatalf("count = %d, %v", count, err)
	}
	if n, tr, al, ar := c.TopCounts(context.Background(), "user", "overall"); n != 42 || tr != 12 || al != 5 || ar != 3 {
		t.Fatalf("counts = %d %d %d %d", n, tr, al, ar)
	}
	if a, err := c.TopArtistsAll(context.Background(), "user", "overall", 3, 1000); err != nil || len(a) != 1 || a[0].Name != "Artist" || a[0].Plays != 20 {
		t.Fatalf("artists = %+v, %v", a, err)
	}
	if a, err := c.TopAlbums(context.Background(), "user", "overall", 12); err != nil || len(a) != 1 || a[0].Artist != "Artist" || a[0].Name != "Album" {
		t.Fatalf("albums = %+v, %v", a, err)
	}
}

func TestKoitoRealReadOnlyAPI(t *testing.T) {
	base := os.Getenv("KOITO_TEST_URL")
	if base == "" {
		t.Skip("set KOITO_TEST_URL for the read-only Koito integration test")
	}
	c := NewKoitoClient(base, "")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	tracks, err := c.RecentTracks(ctx, "", 3)
	if err != nil || len(tracks) == 0 || tracks[0].Name == "" || tracks[0].Artist.Text == "" {
		t.Fatalf("Koito recent tracks failed: %v", err)
	}
	n, _, _, _, err := c.counts(ctx, "overall")
	if err != nil || n <= 0 {
		t.Fatalf("Koito all-time stats = %d, %v", n, err)
	}
	artists, err := c.TopArtistsAll(ctx, "", "overall", 1, 3)
	if err != nil || len(artists) == 0 || artists[0].Name == "" || artists[0].Plays <= 0 {
		t.Fatalf("Koito top artists failed: %v", err)
	}
	albums, err := c.TopAlbums(ctx, "", "overall", 3)
	if err != nil || len(albums) == 0 || albums[0].Name == "" || albums[0].Plays <= 0 {
		t.Fatalf("Koito top albums failed: %v", err)
	}
	t.Logf("Koito: %d total listens; %d recent tracks, %d artists, %d albums", n, len(tracks), len(artists), len(albums))
}

func TestKoitoImageProxyServesOnlyImage(t *testing.T) {
	path := "/image/2596e911-d169-4324-8d58-cffae7387ba3/300x300.webp"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "image/webp")
		fmt.Fprint(w, "image-data")
	}))
	defer srv.Close()
	p := &MusicPlugin{lastfm: NewKoitoClient(srv.URL, "")}
	w := httptest.NewRecorder()
	p.HandleKoitoImage(w, httptest.NewRequest(http.MethodGet, "/api/music/koito-image"+path, nil))
	if w.Code != http.StatusOK || w.Body.String() != "image-data" || w.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("unexpected image response: %d %q", w.Code, w.Body.String())
	}
}

func TestKoitoImageProxyRejectsOtherPaths(t *testing.T) {
	p := &MusicPlugin{lastfm: NewKoitoClient("http://127.0.0.1:1", "")}
	for _, path := range []string{"/api/music/koito-image/../../apis/web/v1/user", "/api/music/koito-image/image/00000000-0000-0000-0000-000000000000/../../secret", "/api/music/koito-image/image/invalid/300x300.webp"} {
		w := httptest.NewRecorder()
		p.HandleKoitoImage(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("path %s: status %d", path, w.Code)
		}
	}
}
