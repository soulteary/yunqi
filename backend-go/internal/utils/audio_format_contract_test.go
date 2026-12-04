package utils

import (
	"encoding/base64"
	"encoding/binary"
	"math"
	"testing"
)

func TestAudioTokenEstimatesDecodeDeclaredAndSniffedContainers(t *testing.T) {
	for _, test := range []struct {
		name    string
		media   []byte
		mime    string
		format  string
		seconds float64
		urlSafe bool
		dataURL bool
	}{
		{name: "large WAV", media: makeWAV(8000, 1, 16, 320000, 320000), format: " .WAVE ", seconds: 20},
		{name: "sniffed FLAC", media: makeFLAC(48000, 120000), seconds: 2.5},
		{name: "FLAC MIME", media: makeFLAC(48000, 120000), mime: "audio/flac", seconds: 2.5},
		{name: "sniffed MPEG 2", media: makeMP3CBR("2", 64, 24000, 24000, false), seconds: 3, urlSafe: true},
		{name: "declared MPEG", media: makeMP3CBR("2", 64, 24000, 24000, false), format: "mpeg", seconds: 3},
		{name: "sniffed ID3", media: makeMP3CBR("1", 128, 48000, 48000, true), seconds: 3},
		{name: "sniffed M4A", media: makeWideM4ATrack(), seconds: 5},
		{name: "M4A data URL", media: makeWideM4ATrack(), mime: "audio/x-m4a; codecs=mp4a", seconds: 5, dataURL: true},
		{name: "sniffed WebM", media: makeFloat32DurationWebM(), seconds: 1.25},
		{name: "declared WebM", media: makeFloat32DurationWebM(), format: "webm", seconds: 1.25},
	} {
		t.Run(test.name, func(t *testing.T) {
			encoded := b64Of(test.media)
			if test.urlSafe {
				encoded = base64.URLEncoding.EncodeToString(test.media)
			}
			if test.dataURL {
				encoded = "data:audio/mp4;base64," + encoded
			}
			assertAudioTokenDuration(t, encoded, test.mime, test.format, test.seconds)
		})
	}
}

func TestAudioTokenEstimatesUseFallbackForUnsupportedContainerMetadata(t *testing.T) {
	for _, test := range []struct {
		name, format string
		bytes        []byte
		seconds      float64
	}{
		{"Ogg bitrate", "ogg", append([]byte("OggS"), make([]byte, 41996)...), 3},
		{"unknown Ogg bitrate", "", append([]byte("OggS"), make([]byte, 47996)...), 3},
		{"live WebM bitrate", "webm", append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x80, 0x18, 0x53, 0x80, 0x67, 0xff}, make([]byte, 17990)...), 3},
		{"truncated M4A bitrate", "m4a", append(makeM4A(48000, 0)[:24], make([]byte, 47976)...), 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertAudioTokenDuration(t, b64Of(test.bytes), "", test.format, test.seconds)
		})
	}
	for _, malformed := range []string{"", "!invalid!!!", "data:audio/wav;base64,"} {
		assertAudioTokenDuration(t, malformed, "", "", 0)
	}
}

func assertAudioTokenDuration(t *testing.T, b64, mime, format string, duration float64) {
	t.Helper()
	if got := estimateAudioDurationSeconds(b64, mime, format); got != duration {
		t.Errorf("audio duration = %v; want %v", got, duration)
	}
	if got, want := estimateAudioTokensFromBase64(b64, mime, format), int(math.Ceil(duration*32)); got != want {
		t.Errorf("audio estimate = %d; want %d tokens", got, want)
	}
}

func makeWideM4ATrack() []byte {
	mediaHeader := make([]byte, 36)
	mediaHeader[0] = 1
	binary.BigEndian.PutUint32(mediaHeader[20:24], 1_000_000_000)
	binary.BigEndian.PutUint64(mediaHeader[24:32], 5_000_000_000)
	track := wrapBox("trak", wrapBox("mdia", wrapBox("mdhd", mediaHeader)))
	movie := make([]byte, 16)
	binary.BigEndian.PutUint32(movie[:4], 1)
	copy(movie[4:8], "moov")
	binary.BigEndian.PutUint64(movie[8:16], uint64(len(movie)+len(track)))
	return append(append(makeM4A(48000, 0)[:24], movie...), track...)
}

func makeFloat32DurationWebM() []byte {
	// The Info element declares a zero scale and a 1250-tick float32 duration.
	header := []byte{0x1a, 0x45, 0xdf, 0xa3, 0x80, 0x18, 0x53, 0x80, 0x67, 0x91,
		0x15, 0x49, 0xa9, 0x66, 0x8c, 0x2a, 0xd7, 0xb1, 0x81, 0x00, 0x44, 0x89, 0x84}
	return binary.BigEndian.AppendUint32(header, math.Float32bits(1250))
}
