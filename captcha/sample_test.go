package captcha

import (
	"os"
	"testing"
)

func TestWriteSamples(t *testing.T) {
	dir := os.Getenv("CAPTCHA_SAMPLES")
	if dir == "" {
		t.Skip("CAPTCHA_SAMPLES not set")
	}
	for i, code := range []string{"K7M9P", "QW3HX", "B8ZT2", "MNRW6"} {
		b, err := generateImage(code)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(dir+"/s"+string(rune('0'+i))+".png", b, 0o644)
	}
}
