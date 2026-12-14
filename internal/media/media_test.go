package media

import (
	"slices"
	"strings"
	"testing"
)

func TestParseTimecode(t *testing.T) {
	good := map[string]float64{
		"90": 90, "0": 0, "1:30": 90, "0:05.5": 5.5, "1:30,5": 90.5,
		"1:02:03": 3723, " 2:00 ": 120, "75:00": 4500, "12.25": 12.25,
	}
	for in, want := range good {
		got, err := ParseTimecode(in)
		if err != nil || got != want {
			t.Errorf("ParseTimecode(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "1:60", "1:2:3:4", "-5", "1:-5", "1.5:00", ":", "NaN", "1e9", "0:0x10"} {
		if got, err := ParseTimecode(in); err == nil {
			t.Errorf("ParseTimecode(%q) = %v; want an error", in, got)
		}
	}
}

func TestFormatTimecode(t *testing.T) {
	for in, want := range map[float64]string{0: "0:00", 5.5: "0:05.5", 90: "1:30", 3723: "1:02:03", 59.96: "1:00", 2.04: "0:02"} {
		if got := FormatTimecode(in); got != want {
			t.Errorf("FormatTimecode(%v) = %q; want %q", in, got, want)
		}
	}
}

func TestKindOf(t *testing.T) {
	cases := []struct {
		name, mime string
		want       Kind
		ok         bool
	}{
		{"clip.MOV", "", Video, true},
		{"song.flac", "application/octet-stream", Audio, true},
		{"photo.JPEG", "image/jpeg", Image, true},
		{"anim.gif", "image/gif", Video, true},
		{"noext", "audio/mpeg", Audio, true},
		{"noext", "video/mp4", Video, true},
		{"notes.pdf", "application/pdf", "", false},
		{"script.sh", "", "", false},
	}
	for _, c := range cases {
		got, ok := KindOf(c.name, c.mime)
		if got != c.want || ok != c.ok {
			t.Errorf("KindOf(%q, %q) = %q, %v; want %q, %v", c.name, c.mime, got, ok, c.want, c.ok)
		}
	}
}

func testTools() *Toolchain {
	enc := map[string]bool{}
	for _, f := range formats {
		for _, e := range f.encoders {
			enc[e] = true
		}
	}
	return &Toolchain{FFmpeg: "ffmpeg", FFprobe: "ffprobe", YtDlp: "yt-dlp", encoders: enc, av1Encoder: "libaom-av1"}
}

func format(t *testing.T, tools *Toolchain, input Kind, id string) Format {
	t.Helper()
	f, ok := tools.Output(input, id)
	if !ok {
		t.Fatalf("no %s output for %s input", id, input)
	}
	return f
}

func TestOutputs(t *testing.T) {
	tools := testTools()
	if _, ok := tools.Output(Audio, "mp4"); ok {
		t.Error("an audio file must not convert to video")
	}
	if _, ok := tools.Output(Image, "mp3"); ok {
		t.Error("an image must not convert to audio")
	}
	if _, ok := tools.Output(Video, "mp3"); !ok {
		t.Error("a video should offer audio extraction")
	}

	tools.av1Encoder = ""
	delete(tools.encoders, "libwebp")
	var ids []string
	for _, f := range tools.Outputs(Image) {
		ids = append(ids, f.ID)
	}
	if !slices.Equal(ids, []string{"png", "jpg"}) {
		t.Errorf("without libwebp and an AV1 encoder, image outputs = %v; want [png jpg]", ids)
	}
}

func TestFFmpegArgsVideo(t *testing.T) {
	tools := testTools()
	h264 := mediaInfo{Duration: 60, HasVideo: true, VideoCodec: "h264", PixFmt: "yuv420p", HasAudio: true, AudioCodec: "aac"}

	args, dur, err := tools.ffmpegArgs(ConvertRequest{Input: "in.mov", Output: "out.mp4", Format: format(t, tools, Video, "mp4")}, h264)
	joined := strings.Join(args, " ")
	if err != nil || dur != 60 {
		t.Fatalf("args error %v, duration %v", err, dur)
	}
	if !strings.Contains(joined, "-c:v copy") || !strings.Contains(joined, "-c:a copy") {
		t.Errorf("compatible streams should be copied: %s", joined)
	}
	if !strings.HasPrefix(joined, "-hide_banner -nostdin -y -loglevel error -protocol_whitelist file -i in.mov") {
		t.Errorf("unexpected prefix: %s", joined)
	}
	if args[len(args)-1] != "out.mp4" {
		t.Errorf("the output must come last: %s", joined)
	}

	// Trimming re-encodes so the cut lands on the exact frame.
	args, dur, err = tools.ffmpegArgs(ConvertRequest{Input: "in.mov", Output: "out.mp4", Format: format(t, tools, Video, "mp4"),
		Trim: &Trim{Start: 5, End: 12.5}}, h264)
	joined = strings.Join(args, " ")
	if err != nil || dur != 7.5 {
		t.Fatalf("trim: error %v, duration %v", err, dur)
	}
	if !strings.Contains(joined, "-ss 5.000 -to 12.500 -i in.mov") || strings.Contains(joined, "copy") || !strings.Contains(joined, "libx264") {
		t.Errorf("trim args: %s", joined)
	}

	// An end past the file is clamped; a start past it is refused.
	_, dur, err = tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Video, "mp4"), Trim: &Trim{Start: 50, End: 500}}, h264)
	if err != nil || dur != 10 {
		t.Errorf("clamped trim: error %v, duration %v; want 10", err, dur)
	}
	if _, _, err = tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Video, "mp4"), Trim: &Trim{Start: 61}}, h264); err == nil {
		t.Error("a trim that starts after the end should fail")
	}

	// 4:4:4 H.264 does not play in most players, so MP4 re-encodes it but MKV keeps it.
	h444 := h264
	h444.PixFmt = "yuv444p"
	args, _, _ = tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Video, "mp4")}, h444)
	if joined = strings.Join(args, " "); !strings.Contains(joined, "libx264") || !strings.Contains(joined, "-pix_fmt yuv420p") {
		t.Errorf("4:4:4 to mp4 should re-encode: %s", joined)
	}
	args, _, _ = tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Video, "mkv")}, h444)
	if joined = strings.Join(args, " "); !strings.Contains(joined, "-c:v copy") {
		t.Errorf("4:4:4 to mkv should copy: %s", joined)
	}

	// VP9 cannot be copied into MP4.
	vp9 := mediaInfo{Duration: 10, HasVideo: true, VideoCodec: "vp9", PixFmt: "yuv420p"}
	args, _, _ = tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Video, "mp4")}, vp9)
	if joined = strings.Join(args, " "); !strings.Contains(joined, "libx264") || strings.Contains(joined, "-c:a") {
		t.Errorf("vp9 without audio to mp4: %s", joined)
	}

	if _, _, err = tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Video, "mp3")}, vp9); err == nil {
		t.Error("extracting audio from a silent video should fail")
	}
	if _, _, err = tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Video, "mp4")}, mediaInfo{HasAudio: true}); err == nil {
		t.Error("converting an audio-only file to video should fail")
	}
}

func TestFFmpegArgsImage(t *testing.T) {
	tools := testTools()
	rgba := mediaInfo{HasVideo: true, VideoCodec: "png", PixFmt: "rgba", Width: 400, Height: 300}

	args, _, err := tools.ffmpegArgs(ConvertRequest{Input: "in.png", Output: "out.jpg", Format: format(t, tools, Image, "jpg"),
		Crop: &Crop{X: 10, Y: 20, W: 101, H: 51}}, rgba)
	joined := strings.Join(args, " ")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joined, "-vf crop=101:51:10:20:exact=1,split[bg][fg]") {
		t.Errorf("crop then flatten expected: %s", joined)
	}

	args, _, _ = tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Image, "webp")}, rgba)
	if joined = strings.Join(args, " "); strings.Contains(joined, "-vf") {
		t.Errorf("webp keeps transparency, no filter expected: %s", joined)
	}

	args, _, err = tools.ffmpegArgs(ConvertRequest{Input: "in.jpg", Output: "out.png", Format: format(t, tools, Image, "png"), StripMetadata: true}, rgba)
	if err != nil {
		t.Fatal(err)
	}
	if joined = strings.Join(args, " "); !strings.Contains(joined, "-map_metadata -1 -fflags +bitexact -flags:v +bitexact") {
		t.Errorf("strip metadata args expected: %s", joined)
	}

	// A crop is checked against the image, in either orientation (EXIF rotation).
	for crop, ok := range map[Crop]bool{
		{0, 0, 400, 300}:   true,
		{0, 0, 300, 400}:   true,
		{350, 0, 100, 50}:  false,
		{0, 0, 401, 300}:   false,
		{5000, 20, 100, 5}: false,
	} {
		_, _, err := tools.ffmpegArgs(ConvertRequest{Format: format(t, tools, Image, "png"), Crop: &crop}, rgba)
		if (err == nil) != ok {
			t.Errorf("crop %+v: err = %v, want ok = %v", crop, err, ok)
		}
	}
}

func TestHasAlpha(t *testing.T) {
	for pix, want := range map[string]bool{
		"rgba": true, "yuva420p": true, "pal8": true, "ya8": true, "gbrap": true, "rgba64be": true,
		"rgb24": false, "yuv420p": false, "yuvj444p": false, "gray": false, "": false,
	} {
		if got := hasAlpha(pix); got != want {
			t.Errorf("hasAlpha(%q) = %v", pix, got)
		}
	}
}

func TestFFmpegMessage(t *testing.T) {
	cases := map[string]string{
		"[mov,mp4 @ 0x55] moov atom not found\nin.mp4: Invalid data found when processing input\n":                                  "This file is damaged or isn't a media file Prism can read.",
		"[Parsed_crop_0 @ 0x1] Invalid too big or non positive size for width '5000' or height '50'\nConversion failed!\n":          "The crop area doesn't fit inside the image.",
		"[vost#0:0/libx264 @ 0x5] [enc:libx264 @ 0x6] Error while opening encoder - maybe incorrect parameters\nConversion failed!": "ffmpeg: Error while opening encoder - maybe incorrect parameters",
		"": "The conversion failed.",
	}
	for in, want := range cases {
		if got := ffmpegMessage(in); got != want {
			t.Errorf("ffmpegMessage(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestYtDlpArgs(t *testing.T) {
	tools := testTools()
	tools.ytdlpExtra = []string{"--js-runtimes", "node"}
	mp4, _ := LinkFormatByID("mp4")
	q720, _ := QualityByID("720")

	args := tools.ytdlpArgs(DownloadRequest{URL: "https://example.com/watch?v=1", Dir: "/work/job", Format: mp4, Quality: q720})
	n := len(args)
	if args[n-2] != "--" || args[n-1] != "https://example.com/watch?v=1" {
		t.Errorf("the link must be the only thing after --: %v", args[n-3:])
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--ignore-config", "--no-playlist", "--js-runtimes node", "--paths /work/job", "--format-sort res:720,vcodec:h264", "--merge-output-format mp4"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}

	mp3, _ := LinkFormatByID("mp3")
	joined = strings.Join(tools.ytdlpArgs(DownloadRequest{URL: "https://example.com/a", Dir: "/d", Format: mp3, Quality: Qualities[0]}), " ")
	if !strings.Contains(joined, "--extract-audio --audio-format mp3") || strings.Contains(joined, "--format-sort") {
		t.Errorf("mp3 args: %s", joined)
	}
}

func TestDownloadProgress(t *testing.T) {
	var title string
	var stages []string
	var progress []float64
	d := &download{expected: 1, log: newTail(1024), ev: DownloadEvents{
		Title:    func(s string) { title = s },
		Stage:    func(s string) { stages = append(stages, s) },
		Progress: func(f float64) { progress = append(progress, f) },
	}}

	for _, line := range []string{
		`prism:title:"Me at the zoo: \"quoted\""`,
		`prism:streams:["137","140"]`,
		`prism:dl:downloading:50:100:NA`,
		`prism:dl:finished:100:100:NA`,
		`prism:dl:downloading:NA:NA:NA`,    // size unknown
		`prism:dl:downloading:25:NA:100.0`, // only an estimate
		`prism:dl:finished:100:NA:NA`,
		`WARNING: something harmless`,
		`prism:pp:started:Merger`,
		`prism:pp:finished:Merger`,
		`prism:pp:started:MoveFiles`,
		`prism:file:"/work/job/Me at the zoo.mp4"`,
	} {
		d.line(line)
	}

	if title != `Me at the zoo: "quoted"` {
		t.Errorf("title = %q", title)
	}
	if want := []float64{0.25, 0.5, -1, 0.625, 1, -1}; !slices.Equal(progress, want) {
		t.Errorf("progress = %v; want %v", progress, want)
	}
	if last := stages[len(stages)-1]; last != "Merging" {
		t.Errorf("last stage = %q; want Merging", last)
	}
	if d.file != "/work/job/Me at the zoo.mp4" {
		t.Errorf("file = %q", d.file)
	}
	if got := d.log.String(); got != "WARNING: something harmless\n" {
		t.Errorf("log = %q", got)
	}

	// A third stream nobody announced must not push the bar past 100%.
	d.line(`prism:dl:downloading:50:100:NA`)
	if last := progress[len(progress)-1]; last < 0 || last > 1 {
		t.Errorf("progress after an unannounced stream = %v", last)
	}
}

func TestYtDlpMessage(t *testing.T) {
	cases := map[string]string{
		"ERROR: [twitter] 123: Unable to download JSON metadata: <urllib3.connection.HTTPSConnection object at 0x7f>: Failed to resolve 'api.x.com' ([Errno -3] Temporary failure in name resolution) (caused by TransportError(...))": "The server couldn't look up that site (DNS failed). Check its internet connection.",
		"ERROR: Unsupported URL: https://example.com/":                                                                "This site isn't supported, or the link doesn't lead to a video.",
		"ERROR: [youtube] abc: Sign in to confirm you're not a bot. Use --cookies-from-browser":                       "The site wants a sign-in to prove this isn't a bot. Try again later.",
		"ERROR: [youtube] abc: Private video. Sign in if you've been granted access":                                  "This video is private.",
		"WARNING: x\nERROR: [vimeo] 99: This clip needs a password; please report this issue on https://github.com/…": "This clip needs a password",
		"Traceback (most recent call last):\n  File \"x\"":                                                            "The download failed.",
	}
	for in, want := range cases {
		if got := ytdlpMessage(in); got != want {
			t.Errorf("ytdlpMessage(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestParseTools(t *testing.T) {
	if got := parseFFmpegVersion("ffmpeg version 7.1.3-0+deb13u1 Copyright (c) 2000-2025 the FFmpeg developers\nbuilt with gcc"); got != "7.1.3" {
		t.Errorf("version = %q; want 7.1.3", got)
	}
	if got := parseFFmpegVersion("ffmpeg version n9.1 Copyright"); got != "9.1" {
		t.Errorf("version = %q; want 9.1", got)
	}
	enc := parseEncoders("Encoders:\n V..... = Video\n ------\n V....D libx264              libx264 H.264\n A....D aac                  AAC (Advanced Audio Coding)\n")
	if !enc["libx264"] || !enc["aac"] || enc["="] || len(enc) != 2 {
		t.Errorf("encoders = %v", enc)
	}
}
