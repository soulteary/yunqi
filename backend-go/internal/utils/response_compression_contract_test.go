package utils

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

func TestResponseDecodersKeepBodyAndMetadataConsistent(t *testing.T) {
	const plain = `{"result":"catalog ready"}`
	for _, tc := range []struct {
		encoding string
		writer   func(*testing.T, io.Writer) io.WriteCloser
	}{
		{"gzip", func(_ *testing.T, w io.Writer) io.WriteCloser { return gzip.NewWriter(w) }},
		{"deflate", func(_ *testing.T, w io.Writer) io.WriteCloser { return zlib.NewWriter(w) }},
		{"zstd", func(t *testing.T, w io.Writer) io.WriteCloser {
			t.Helper()
			encoder, err := zstd.NewWriter(w)
			require.NoError(t, err)
			return encoder
		}},
	} {
		t.Run(tc.encoding, func(t *testing.T) {
			var encoded bytes.Buffer
			writer := tc.writer(t, &encoded)
			_, err := io.WriteString(writer, plain)
			require.NoError(t, err)
			require.NoError(t, writer.Close())
			response := &http.Response{Header: http.Header{"Content-Encoding": {tc.encoding}, "Content-Length": {"100"}},
				Body: io.NopCloser(bytes.NewReader(encoded.Bytes())), ContentLength: int64(encoded.Len())}
			decoded, err := DecompressResponseBytesIfNeeded(response, encoded.Bytes())
			require.NoError(t, err)
			require.Equal(t, plain, string(decoded))
			require.NoError(t, DecompressResponseBodyIfNeeded(response))
			require.Empty(t, response.Header.Get("Content-Encoding"))
			require.Empty(t, response.Header.Get("Content-Length"))
			require.EqualValues(t, -1, response.ContentLength)
			require.True(t, response.Uncompressed)
			decoded, err = io.ReadAll(response.Body)
			require.NoError(t, err)
			require.Equal(t, plain, string(decoded))
			require.NoError(t, response.Body.Close())
		})
	}
}

func TestResponseDecoderReportsInvalidEncodingsAndRetainsFallbackBytes(t *testing.T) {
	payload := []byte("plain fixture")
	for _, encoding := range []string{"gzip", "deflate", "zstd", "unsupported"} {
		response := &http.Response{Header: http.Header{"Content-Encoding": {encoding}}}
		require.Equal(t, payload, DecompressGzipIfNeeded(response, payload))
		_, err := DecompressResponseBytesIfNeeded(response, payload)
		require.Error(t, err)
	}
	response := &http.Response{Header: http.Header{"Content-Encoding": {"identity"}}, Body: io.NopCloser(bytes.NewReader(payload))}
	require.NoError(t, DecompressResponseBodyIfNeeded(response))
	require.False(t, response.Uncompressed)
	require.Equal(t, "identity", response.Header.Get("Content-Encoding"))
	require.NoError(t, response.Body.Close())
	require.Equal(t, payload, DecompressGzipIfNeeded(nil, payload))
}
