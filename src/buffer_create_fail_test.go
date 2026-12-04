package src

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/avfs/avfs"
	"github.com/avfs/avfs/vfs/memfs"
)

// nilFileOnErrorVFS wraps a VFS so that a failing Create returns an untyped
// nil avfs.File. The bundled memfs/osfs backends return a typed nil pointer
// whose Close happens to be nil-safe; callers must not rely on that.
type nilFileOnErrorVFS struct {
	avfs.VFS
}

func (v nilFileOnErrorVFS) Create(name string) (avfs.File, error) {
	f, err := v.VFS.Create(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// TestHandleTSStreamCreateFailureDoesNotPanic verifies that when the buffer
// file cannot be created, handleTSStream returns an error instead of calling
// Close on the file value returned alongside that error.
func TestHandleTSStreamCreateFailureDoesNotPanic(t *testing.T) {
	tests := []struct {
		name string
		vfs  func() avfs.VFS
	}{
		{"memfs", func() avfs.VFS { return memfs.New() }},
		{"untyped nil file on error", func() avfs.VFS { return nilFileOnErrorVFS{memfs.New()} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runHandleTSStreamCreateFailure(t, tt.vfs())
		})
	}
}

func runHandleTSStreamCreateFailure(t *testing.T, fs avfs.VFS) {
	oldSettings := Settings
	oldVFS := bufferVFS
	t.Cleanup(func() {
		Settings = oldSettings
		bufferVFS = oldVFS
	})

	bufferVFS = fs
	Settings.BufferSize = 1024

	playlistID := "M-createfail"
	md5 := "createfailmd5"
	// The folder is never created, so bufferVFS.Create fails for any file in it.
	tmpFolder := "/xteve_test_missing_folder/"

	stream := ThisStream{
		URL:        "http://upstream.invalid/stream.ts",
		Folder:     tmpFolder,
		PlaylistID: playlistID,
		MD5:        md5,
	}

	var clients ClientConnection
	clients.Connection = 1
	BufferClients.Store(playlistID+md5, &clients)
	t.Cleanup(func() { BufferClients.Delete(playlistID + md5) })

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"video/mp2t"}},
		Body:       io.NopCloser(strings.NewReader("")),
	}

	var reported []error
	addErrorToStream := func(err error) { reported = append(reported, err) }

	tmpSegment := 1
	buffer := make([]byte, 1024*Settings.BufferSize)
	var bandwidth BandwidthCalculation

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("handleTSStream panicked: %v", r)
		}
	}()

	retry, err := stream.handleTSStream(t.Context(), resp, 0, playlistID, tmpFolder, &tmpSegment, addErrorToStream, buffer, &bandwidth, 0)
	if err == nil {
		t.Fatal("expected an error when the buffer file cannot be created")
	}
	if retry {
		t.Error("expected no retry when the buffer file cannot be created")
	}
	if len(reported) == 0 {
		t.Error("expected the error to be reported via addErrorToStream")
	}
}
