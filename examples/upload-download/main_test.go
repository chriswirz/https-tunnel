package main

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A file is served with the type it actually is, and rendered inline when that is safe.
func TestDownloadContentType(t *testing.T) {
	root := t.TempDir()
	// A one pixel GIF, so the sniffing path has real bytes to work with.
	gif := []byte("GIF89a\x01\x00\x01\x00\x00\xff\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x00;")

	cases := []struct {
		file        string
		body        []byte
		ctype       string
		disposition string
	}{
		{"notes.txt", []byte("hello"), "text/plain; charset=utf-8", "inline"},
		{"rows.csv", []byte("a,b\n1,2\n"), "text/plain; charset=utf-8", "inline"},
		{"pixel.gif", gif, "image/gif", "inline"},
		{"noextension", gif, "image/gif", "inline"}, // sniffed, not named
		{"data.json", []byte(`{"a":1}`), "application/json", "inline"},
		// Script bearing types stay attachments: the tunnel serves them from the site's own origin.
		{"page.html", []byte("<h1>hi</h1>"), "text/html; charset=utf-8", "attachment"},
		{"vector.svg", []byte("<svg/>"), "image/svg+xml", "attachment"},
		{"bundle.zip", []byte("PK\x03\x04rest"), "application/zip", "attachment"},
	}

	for _, c := range cases {
		if err := os.WriteFile(filepath.Join(root, c.file), c.body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	a, err := newApp(root, "pw", "", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.newSession()
	if err != nil {
		t.Fatal(err)
	}

	get := func(path string) *http.Response {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: id})
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		return rec.Result()
	}

	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			res := get("/files/" + c.file)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("status %d", res.StatusCode)
			}
			if got := res.Header.Get("Content-Type"); got != c.ctype {
				t.Errorf("Content-Type = %q, want %q", got, c.ctype)
			}
			want := c.disposition + "; filename*=UTF-8''" + c.file
			if got := res.Header.Get("Content-Disposition"); got != want {
				t.Errorf("Content-Disposition = %q, want %q", got, want)
			}
			if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q", got)
			}

			// Sniffing reads the first bytes; the body must still arrive whole.
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(body, c.body) {
				t.Errorf("body = %q, want %q", body, c.body)
			}

			// ?download=1 forces the save even for a type that would otherwise open in a tab.
			res = get("/files/" + c.file + "?download=1")
			if got := res.Header.Get("Content-Disposition"); got[:len("attachment")] != "attachment" {
				t.Errorf("forced download gave %q", got)
			}
		})
	}
}

// An upload cancelled part way through, as the queue's Cancel button does, leaves nothing behind: not the file,
// and not the temporary file it was being written to. The tunnel delivers a cancel as a body that fails with an
// error; a body that merely stops short is covered too.
func TestCancelledUploadLeavesNoFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(*io.PipeWriter)
	}{
		{"aborted", func(pw *io.PipeWriter) { pw.CloseWithError(errors.New("client went away")) }},
		{"truncated", func(pw *io.PipeWriter) { pw.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			a, err := newApp(root, "pw", "", 1<<30)
			if err != nil {
				t.Fatal(err)
			}
			id, err := a.newSession()
			if err != nil {
				t.Fatal(err)
			}

			pr, pw := io.Pipe()
			mw := multipart.NewWriter(pw)
			req := httptest.NewRequest("POST", "/api/upload?path=", pr)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: id})
			rec := httptest.NewRecorder()
			served := make(chan struct{})
			go func() { a.ServeHTTP(rec, req); close(served) }()

			part, err := mw.CreateFormFile("files", "big.bin")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(bytes.Repeat([]byte("x"), 64<<10)); err != nil {
				t.Fatal(err)
			}

			// The temporary file exists while the upload is in flight.
			deadline := time.Now().Add(5 * time.Second)
			for {
				tmps, _ := filepath.Glob(filepath.Join(root, ".upload-*"))
				if len(tmps) == 1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("no temporary file appeared during the upload")
				}
				time.Sleep(10 * time.Millisecond)
			}

			tc.end(pw)
			<-served

			if rec.Code == http.StatusOK {
				t.Errorf("cancelled upload answered 200: %s", rec.Body)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				t.Errorf("left behind: %s", e.Name())
			}
		})
	}
}

// -listen takes a bare port or a full address, and the URL printed for it is one a browser can open.
func TestLocalListenAddress(t *testing.T) {
	for in, want := range map[string]string{
		"8080":           ":8080",
		":8080":          ":8080",
		"127.0.0.1:8080": "127.0.0.1:8080",
		"[::1]:8080":     "[::1]:8080",
	} {
		if got := localAddr(in); got != want {
			t.Errorf("localAddr(%q) = %q, want %q", in, got, want)
		}
	}
	ips := []net.IP{
		net.ParseIP("127.0.0.1"), net.ParseIP("::1"), // loopback: shown as localhost
		net.ParseIP("192.168.1.20"), net.ParseIP("10.0.0.5"),
		net.ParseIP("fe80::1"), // link local: unusable in a URL
		net.ParseIP("2001:db8::7"),
		net.ParseIP("192.168.1.20"), // a duplicate, as two interfaces can report
	}
	for in, want := range map[string][]string{
		"[::]:8080":      {"http://localhost:8080", "http://192.168.1.20:8080", "http://10.0.0.5:8080", "http://[2001:db8::7]:8080"},
		"0.0.0.0:8080":   {"http://localhost:8080", "http://192.168.1.20:8080", "http://10.0.0.5:8080"},
		"127.0.0.1:8080": {"http://127.0.0.1:8080"},
		"[::1]:8080":     {"http://[::1]:8080"},
	} {
		addr, err := net.ResolveTCPAddr("tcp", in)
		if err != nil {
			t.Fatal(err)
		}
		if got := reachableURLs(addr, ips); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("reachableURLs(%s) = %q, want %q", in, got, want)
		}
	}
}

// The sign-in cookie is Secure through the tunnel, which is HTTPS, and not on the -listen port, which is
// plain HTTP and would otherwise lose the cookie on any host but localhost. A header cannot fake the latter.
func TestLoginCookieSecureOnlyThroughTunnel(t *testing.T) {
	a, err := newApp(t.TempDir(), "pw", "", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	login := func(h http.Handler, header map[string]string) *http.Cookie {
		req := httptest.NewRequest("POST", "/login", strings.NewReader("password=pw"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookie {
				return c
			}
		}
		t.Fatalf("no session cookie; status %d", rec.Code)
		return nil
	}
	if c := login(a, nil); !c.Secure {
		t.Error("tunnel login cookie is not Secure")
	}
	if c := login(markLocal(a), nil); c.Secure {
		t.Error("local login cookie is Secure, so a LAN browser over http would drop it")
	}
	if c := login(a, map[string]string{"X-Forwarded-Proto": "http"}); !c.Secure {
		t.Error("a request header turned off Secure on the tunnel")
	}
}
