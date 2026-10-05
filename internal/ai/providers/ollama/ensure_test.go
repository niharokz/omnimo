package ollama

import "testing"

func TestEstimateSizeGB(t *testing.T) {
	cases := []struct {
		tag       string
		wantKnown bool
		wantGB    float64 // only checked when wantKnown
	}{
		{"qwen2.5:7b-instruct-q4_K_M", true, 7 * 4.5 / 8.0},
		{"qwen2.5:1.5b-instruct-q4_K_M", true, 1.5 * 4.5 / 8.0},
		{"llama3:8b-instruct-q8_0", true, 8 * 8.5 / 8.0},
		{"llama3:70b-fp16", true, 70 * 16.5 / 8.0},
		{"tinymodel:2b-q2_K", true, 2 * 2.5 / 8.0},
		{"some-custom-tag-without-size", false, 0},
		{"latest", false, 0},
	}
	for _, c := range cases {
		gb, known := estimateSizeGB(c.tag)
		if known != c.wantKnown {
			t.Errorf("estimateSizeGB(%q) known = %v, want %v", c.tag, known, c.wantKnown)
			continue
		}
		if known && (gb < c.wantGB-0.01 || gb > c.wantGB+0.01) {
			t.Errorf("estimateSizeGB(%q) = %.3f, want ~%.3f", c.tag, gb, c.wantGB)
		}
	}
}

func TestFormatGB(t *testing.T) {
	if got := formatGB(4.0); got != "4.0GB" {
		t.Errorf("formatGB(4.0) = %q, want %q", got, "4.0GB")
	}
}
