package app

import "testing"

func TestVideoEmbed(t *testing.T) {
	cases := map[string]string{
		"https://youtu.be/dQw4w9WgXcQ":                              "https://www.youtube-nocookie.com/embed/dQw4w9WgXcQ?rel=0&playsinline=1",
		"https://www.facebook.com/somepage/videos/1234567890/":      "https://www.facebook.com/plugins/video.php?href=https%3A%2F%2Fwww.facebook.com%2Fsomepage%2Fvideos%2F1234567890%2F&show_text=false&width=734",
		"https://www.instagram.com/reel/ABC123xyz/":                 "https://www.instagram.com/p/ABC123xyz/embed",
		"https://www.tiktok.com/@someone/video/7312345678901234567": "https://www.tiktok.com/embed/v2/7312345678901234567",
		"https://example.com/v.mp4":                                 "",
	}
	for in, want := range cases {
		if got := videoEmbed(in); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
}
