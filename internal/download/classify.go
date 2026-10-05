package download

import "regexp"

// Kind values. "ytdlp" replaces the old, narrower "youtube" classification:
// anything that isn't a magnet/torrent and doesn't obviously look like a
// direct file download is tried through yt-dlp first (it supports hundreds
// of sites), falling back to the native direct downloader if yt-dlp itself
// reports the URL as unsupported. See runSubprocess/runYtdlp.
const (
	KindTorrent = "torrent"
	KindYtdlp   = "ytdlp"
	KindDirect  = "direct"
)

var (
	magnetRe  = regexp.MustCompile(`(?i)^magnet:`)
	torrentRe = regexp.MustCompile(`(?i)\.torrent($|\?)`)

	// directFileRe matches URLs whose path clearly ends in a common
	// downloadable-file extension (ignoring any query string) — these skip
	// yt-dlp entirely and go straight to the native resumable downloader.
	directFileRe = regexp.MustCompile(`(?i)\.(zip|tar|gz|tgz|bz2|xz|7z|rar|iso|img|pdf|epub|mobi|exe|msi|dmg|apk|deb|rpm|mp3|flac|wav|mp4|mkv|avi|mov|webm|csv|json|txt|bin|sqlite|db)(\?.*)?$`)
)

// classify buckets a URL into one of KindTorrent/KindYtdlp/KindDirect. Pure
// and side-effect-free so it's covered by download_test.go without any
// network or subprocess calls.
func classify(url string) string {
	switch {
	case magnetRe.MatchString(url), torrentRe.MatchString(url):
		return KindTorrent
	case directFileRe.MatchString(url):
		return KindDirect
	default:
		return KindYtdlp
	}
}

// ytdlpUnsupported reports whether yt-dlp's own stderr/stdout output
// indicates the URL isn't one of its supported sites (as opposed to some
// other failure, e.g. a network error, which should surface as a normal
// job failure rather than fall back to the native downloader).
var ytdlpUnsupportedRe = regexp.MustCompile(`(?i)unsupported url`)

func ytdlpUnsupported(output string) bool {
	return ytdlpUnsupportedRe.MatchString(output)
}
