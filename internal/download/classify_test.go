package download

import "testing"

func TestClassify(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"magnet:?xt=urn:btih:abcdef1234567890", KindTorrent},
		{"https://example.com/file.torrent", KindTorrent},
		{"https://example.com/file.torrent?src=rss", KindTorrent},
		{"https://example.com/archive.zip", KindDirect},
		{"https://example.com/movie.mp4?token=abc", KindDirect},
		{"https://example.com/report.pdf", KindDirect},
		{"https://www.youtube.com/watch?v=abc123", KindYtdlp},
		{"https://youtu.be/abc123", KindYtdlp},
		{"https://vimeo.com/12345", KindYtdlp},
		{"https://example.com/some/page", KindYtdlp},
	}
	for _, c := range cases {
		if got := classify(c.url); got != c.want {
			t.Errorf("classify(%q) = %q, want %q", c.url, got, c.want)
		}
	}
}

func TestYtdlpUnsupported(t *testing.T) {
	cases := []struct {
		output string
		want   bool
	}{
		{"ERROR: Unsupported URL: https://example.com/page", true},
		{"ERROR: unsupported URL detected", true},
		{"ERROR: Unable to download webpage: HTTP Error 404", false},
		{"", false},
	}
	for _, c := range cases {
		if got := ytdlpUnsupported(c.output); got != c.want {
			t.Errorf("ytdlpUnsupported(%q) = %v, want %v", c.output, got, c.want)
		}
	}
}

func TestLooksLikeURL(t *testing.T) {
	cases := []struct {
		s    string
		want bool
	}{
		{"https://example.com", true},
		{"http://example.com", true},
		{"magnet:?xt=urn:btih:abc", true},
		{"--audio", false},
		{"-a", false},
		{"not a url", false},
	}
	for _, c := range cases {
		if got := LooksLikeURL(c.s); got != c.want {
			t.Errorf("LooksLikeURL(%q) = %v, want %v", c.s, got, c.want)
		}
	}
}
