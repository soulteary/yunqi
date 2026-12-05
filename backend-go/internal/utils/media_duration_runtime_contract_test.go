package utils

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMediaDurationSniffsWAVAndHandlesURLSafeDataWithoutPadding(t *testing.T) {
	wav := makeWAV(8000, 1, 16, 24000, 12)
	assertAudioTokenDuration(t, b64Of(wav), "", "", 1.5)

	data := []byte{0xfd, 0xab, 0xf0, 0xff, 0xfa}
	encoded := base64.RawURLEncoding.EncodeToString(data)
	require.Equal(t, data, decodeBase64Prefix(encoded))
	require.Equal(t, data, decodeBase64Prefix(" "+encoded[:3]+"\n"+encoded[3:]+" "))
}

func TestMediaDurationReadsLowSampleRateXingFrameCounts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		version    string
		headerRate int
		playbackHz int
		offset     int
		frames     uint32
	}{
		{"MPEG1 mono", "1", 48000, 48000, 21, 125},
		{"MPEG2 mono", "2", 24000, 24000, 13, 125},
		{"MPEG2.5 mono", "2", 24000, 12000, 13, 125},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := make([]byte, 66)
			sampleBlock := 576.0
			bitrate := 64
			if tc.version == "1" {
				bitrate = 128
				sampleBlock = 1152.0
			}
			copy(head, makeMP3FrameHeader(tc.version, bitrate, tc.headerRate, false))
			if tc.name == "MPEG2.5 mono" {
				header := binary.BigEndian.Uint32(head[:4])
				binary.BigEndian.PutUint32(head[:4], header&^(0x3<<19))
			}
			copy(head[tc.offset:], "Info")
			binary.BigEndian.PutUint32(head[tc.offset+4:], 1)
			binary.BigEndian.PutUint32(head[tc.offset+8:], tc.frames)
			assertAudioTokenDuration(t, b64Of(head), "", "mp3", sampleBlock*float64(tc.frames)/float64(tc.playbackHz))
		})
	}
}

func TestMediaDurationUsesConservativeFallbackForMissingFLACAndMPEGMetadata(t *testing.T) {
	mp3WithoutSync := append([]byte("ID3\x04\x00\x00\x00\x00\x00\x00"), []byte(strings.Repeat("a", 47_990))...)
	invalidMP3Rate := makeMP3CBR("1", 128, 48000, 48000, false)
	invalidMP3Rate[2] &^= 0xf0
	metadataWithoutSamples := make([]byte, 150000)
	copy(metadataWithoutSamples, makeFLAC(48000, 0))
	absentStreamInfo := make([]byte, 150000)
	copy(absentStreamInfo, makeFLAC(48000, 48000))
	absentStreamInfo[8] = 1
	for _, tc := range []struct {
		name    string
		format  string
		payload []byte
		seconds float64
	}{
		{"MPEG without a frame", "mp3", mp3WithoutSync, 3},
		{"MPEG without a known rate", "mp3", invalidMP3Rate, 3},
		{"FLAC without sample count", "flac", metadataWithoutSamples, 1.5},
		{"short FLAC header", "flac", []byte("fLaC"), 0.00006},
		{"FLAC without usable stream header", "flac", absentStreamInfo, 1.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertAudioTokenDuration(t, b64Of(tc.payload), "", tc.format, tc.seconds)
		})
	}
}
