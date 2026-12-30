package httpapi

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func TestUIReleaseSwitch(t *testing.T) {
	dir := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"first", "second", "broken"} {
		check(os.Mkdir(filepath.Join(dir, name), 0755))
		if name != "broken" {
			check(os.WriteFile(filepath.Join(dir, name, "index.html"), []byte(name), 0644))
		}
	}
	h := releaseHandler(dir, "v1", fstest.MapFS{"index.html": {Data: []byte("embedded")}})
	get := func(want, etag string) string {
		t.Helper()
		r := httptest.NewRequest("GET", "/chats", nil)
		r.Header.Set("If-None-Match", etag)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || w.Body.String() != want {
			t.Fatalf("got %d %q, want %q", w.Code, w.Body.String(), want)
		}
		return w.Header().Get("ETag")
	}
	swap := func(target string) {
		check(os.Symlink(target, filepath.Join(dir, "next")))
		check(os.Rename(filepath.Join(dir, "next"), filepath.Join(dir, "v1")))
	}
	check(os.Symlink("second", filepath.Join(dir, "v2")))
	get("embedded", "")
	swap("first")
	tag := get("first", "")
	swap("second")
	tag = get("second", tag)
	swap("first")
	get("first", tag)
	for _, bad := range []string{"broken", "missing", "../first", dir, "."} {
		swap(bad)
		get("embedded", "")
	}
	check(os.Remove(filepath.Join(dir, "v1")))
	get("embedded", "")
}
