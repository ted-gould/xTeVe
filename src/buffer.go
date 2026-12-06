package src

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"maps"
	"slices"

	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"xteve/src/mpegts"

	"github.com/avfs/avfs"
	"github.com/avfs/avfs/vfs/memfs"
	"github.com/avfs/avfs/vfs/osfs"
)

var errTunerLimitReached = errors.New("tuner limit reached")

func createStreamID(stream map[int]ThisStream) (streamID int) {
	var debug string

	streamID = 0
	for i := 0; i <= len(stream); i++ {
		if _, ok := stream[i]; !ok {
			streamID = i
			break
		}
	}

	debug = fmt.Sprintf("Streaming Status:Stream ID = %d", streamID)
	showDebug(debug, 1)

	return
}

func reserveStreamSlot(playlistID, streamingURL, channelName string) (*Playlist, ThisStream, ThisClient, int, bool, error) {
	Lock.Lock()
	defer Lock.Unlock()

	if p, ok := BufferInformation.Load(playlistID); !ok {
		playlist, stream, client, streamID, err := createNewPlaylist(playlistID, streamingURL, channelName)
		return playlist, stream, client, streamID, true, err
	} else {
		// Playlist is already being used for streaming
		if playlist, ok := p.(*Playlist); ok {
			stream, client, streamID, newStream, err := handleExistingPlaylist(playlist, playlistID, streamingURL, channelName)
			return playlist, stream, client, streamID, newStream, err
		}
		return nil, ThisStream{}, ThisClient{}, -1, false, errors.New("invalid playlist type in map")
	}
}

func createNewPlaylist(playlistID, streamingURL, channelName string) (*Playlist, ThisStream, ThisClient, int, error) {
	var playlistType string
	var stream ThisStream
	var client ThisClient

	// Playlist is not yet used, create Default Values for the Playlist
	playlist := &Playlist{}
	playlist.Folder = System.Folder.Temp + playlistID + string(os.PathSeparator)
	playlist.PlaylistID = playlistID
	playlist.Streams = make(map[int]ThisStream)
	playlist.Clients = make(map[int]ThisClient)

	err := checkVFSFolder(playlist.Folder, bufferVFS)
	if err != nil {
		return playlist, stream, client, -1, err
	}

	switch playlist.PlaylistID[0:1] {
	case "M":
		playlistType = "m3u"
	case "H":
		playlistType = "hdhr"
	}

	playlist.Tuner = getTuner(playlistID, playlistType)
	playlist.PlaylistName = getProviderParameter(playlist.PlaylistID, playlistType, "name")

	// Create Default Values for the Stream
	streamID := createStreamID(playlist.Streams)

	client.Connection = 1
	stream.URL = streamingURL
	stream.ChannelName = channelName
	stream.Status = false
	// Populated from updateStreamWithMetadata
	stream.MD5, err = getMD5(streamingURL)
	if err != nil {
		return playlist, stream, client, -1, err
	}
	stream.Folder = playlist.Folder + stream.MD5 + string(os.PathSeparator)
	stream.PlaylistID = playlistID
	stream.PlaylistName = playlist.PlaylistName

	playlist.Streams[streamID] = stream
	playlist.Clients[streamID] = client

	BufferInformation.Store(playlistID, playlist)
	return playlist, stream, client, streamID, nil
}

func handleExistingPlaylist(playlist *Playlist, playlistID, streamingURL, channelName string) (ThisStream, ThisClient, int, bool, error) {
	var stream ThisStream
	var client ThisClient
	var streamID int
	newStream := true

	for id := range playlist.Streams {
		stream = playlist.Streams[id]
		client = playlist.Clients[id]

		if streamingURL == stream.URL {
			streamID = id
			newStream = false
			client.Connection++

			playlist.Clients[streamID] = client

			if c, ok := BufferClients.Load(playlistID + stream.MD5); ok {
				if clients, ok := c.(*ClientConnection); ok {
					clients.Connection = clients.Connection + 1
					showInfo(fmt.Sprintf("Streaming Status:Channel: %s (Clients: %d)", stream.ChannelName, clients.Connection))
				}
			}
			break
		}
	}

	// New Stream for an already active Playlist
	if newStream {
		if len(playlist.Streams) >= playlist.Tuner {
			showInfo(fmt.Sprintf("Streaming Status:Playlist: %s - No new connections available. Tuner = %d", playlist.PlaylistName, playlist.Tuner))
			return stream, client, -1, false, errTunerLimitReached
		}

		// Playlist allows another Stream (The Tuner limit has not yet been reached)
		stream = ThisStream{}
		client = ThisClient{}
		streamID = createStreamID(playlist.Streams)

		client.Connection = 1
		stream.URL = streamingURL
		stream.ChannelName = channelName
		stream.Status = false
		// Populated from updateStreamWithMetadata
		var err error
		stream.MD5, err = getMD5(streamingURL)
		if err != nil {
			return stream, client, -1, false, err
		}
		stream.Folder = playlist.Folder + stream.MD5 + string(os.PathSeparator)
		stream.PlaylistID = playlistID
		stream.PlaylistName = playlist.PlaylistName

		playlist.Streams[streamID] = stream
		playlist.Clients[streamID] = client
	}

	return stream, client, streamID, newStream, nil
}

func bufferingStream(playlistID, streamingURL, channelName string, w http.ResponseWriter, r *http.Request) {
	time.Sleep(time.Duration(Settings.BufferTimeout) * time.Millisecond)

	var playlist *Playlist
	var stream ThisStream
	var streaming = false
	var streamID int
	var timeOut = 0
	var newStream bool
	var err error

	rc := http.NewResponseController(w)

	w.Header().Set("Connection", "close")

	playlist, stream, _, streamID, newStream, err = reserveStreamSlot(playlistID, streamingURL, channelName)
	if err != nil {
		if err == errTunerLimitReached {
			serveStreamLimitVideo(w)
		} else {
			ShowError(err, 000)
			httpStatusError(w, r, 404)
		}
		return
	}

	// Check whether the Stream is already being played by another Client
	if !playlist.Streams[streamID].Status && newStream {
		// New buffer is required.
		// The stream entry is now created atomically in reserveStreamSlot.
		var clients ClientConnection
		clients.Connection = 1
		BufferClients.Store(playlistID+stream.MD5, &clients)

		switch Settings.Buffer {
		case "xteve":
			// Extract span from request context and create a detached context with it
			span := trace.SpanFromContext(r.Context())
			ctx := trace.ContextWithSpan(context.WithoutCancel(r.Context()), span)
			go connectToStreamingServer(streamID, playlistID, ctx)
		default:
			break
		}

		showInfo(fmt.Sprintf("Streaming Status:Playlist: %s - Tuner: %d / %d", playlist.PlaylistName, len(playlist.Streams), playlist.Tuner))

	}

	w.WriteHeader(200)

	for { // Loop 1: Wait until the first Segment has been downloaded by the Buffer
		if p, ok := BufferInformation.Load(playlistID); ok {
			var ok bool
			if playlist, ok = p.(*Playlist); !ok {
				// Should not happen
				return
			}

			if stream, ok := playlist.Streams[streamID]; ok {
				if !stream.StreamFinished && len(stream.CompletedSegments) < max(Settings.BufferSegments, 1) {
					timeOut++

					time.Sleep(time.Duration(100) * time.Millisecond)

					if c, ok := BufferClients.Load(playlistID + stream.MD5); ok {
						if clients, ok := c.(*ClientConnection); ok {
							if clients.Error != nil || timeOut > 200 {
								killClientConnection(streamID, stream.PlaylistID, false)
								return
							}
						}
					}
					continue
				}

				stream.OldSegments = []string{}
				sentSegments := make(map[string]bool)

				for { // Loop 2: Temporary files are available, Data can be sent to the Client
					shouldBreak, sendErr := sendSegmentsToClient(r.Context(), playlistID, streamID, &stream, w, rc, &streaming, sentSegments)
					if sendErr != nil {
						// Error implies connection should be killed and we return
						return
					}
					if shouldBreak {
						return
					}
				} // End of Loop 2
			} else {
				// Stream not available
				killClientConnection(streamID, stream.PlaylistID, false)
				showInfo(fmt.Sprintf("Streaming Status:Playlist: %s - Tuner: %d / %d", playlist.PlaylistName, len(playlist.Streams), playlist.Tuner))
				return
			}
		} // End of Buffer Information
	} // End of Loop 1
}

func serveStreamLimitVideo(w http.ResponseWriter) {
	content, err := webUI.ReadFile("video/stream-limit.bin")
	if err == nil {
		w.WriteHeader(200)
		w.Header().Set("Content-type", "video/mpeg")
		w.Header().Set("Content-Length:", "0")

		for i := 1; i < 60; i++ {
			_ = i
			if _, errWrite := w.Write(content); errWrite != nil {
				// Log error and break, client connection is likely gone
				return
			}
			time.Sleep(time.Duration(500) * time.Millisecond)
		}
	}
}

func sendSegmentsToClient(ctx context.Context, playlistID string, streamID int, stream *ThisStream, w http.ResponseWriter, rc *http.ResponseController, streaming *bool, sentSegments map[string]bool) (bool, error) {
	// Monitor HTTP Client connection
	select {
	case <-ctx.Done():
		killClientConnection(streamID, playlistID, false)
		return true, ctx.Err()
	default:
	}

	// --- New logic for handling multiple clients ---

	// 1. Get a copy of the segments from the shared buffer, safely
	segmentsToProcess, isStreamFinished, streamRemoved := getSegmentsAndStatus(playlistID, streamID)
	if streamRemoved {
		return true, errors.New("stream removed")
	}

	if c, ok := BufferClients.Load(playlistID + stream.MD5); ok {
		if clients, ok := c.(*ClientConnection); ok {
			if clients.Error != nil {
				ShowError(clients.Error, 0)
				killClientConnection(streamID, playlistID, false)
				return true, clients.Error
			}
		}
	} else {
		return true, errors.New("client connection not found")
	}

	if _, err := bufferVFS.Stat(stream.Folder); fsIsNotExistErr(err) {
		killClientConnection(streamID, playlistID, false)
		return true, err
	}

	// 2. Determine which segments to send to this client
	var filesToSend []segmentToSend
	for i, segInfo := range segmentsToProcess {
		if _, alreadySent := sentSegments[segInfo.Filename]; !alreadySent {
			filesToSend = append(filesToSend, segmentToSend{Filename: segInfo.Filename, Index: i})
		}
	}

	// 3. Send the files and update state
	for _, fts := range filesToSend {
		if err := sendSingleSegmentToClient(fts, stream, streamID, playlistID, w, rc, streaming, sentSegments); err != nil {
			return true, err
		}
	}

	// Clean up old segment files from disk
	if len(stream.OldSegments) > 20 {
		fileToRemove := stream.Folder + stream.OldSegments[0]
		if err := bufferVFS.RemoveAll(getPlatformFile(fileToRemove)); err != nil {
			ShowError(err, 4007)
		}
		stream.OldSegments = slices.Delete(stream.OldSegments, 0, 1)
	}

	// 4. Wait if there's nothing to do
	if len(filesToSend) == 0 {
		if isStreamFinished {
			killClientConnection(streamID, playlistID, false)
			return true, nil // No more files and stream is finished
		}
		time.Sleep(time.Duration(100) * time.Millisecond)
	}

	return false, nil
}

type segmentToSend struct {
	Filename string
	Index    int
}

func sendSingleSegmentToClient(fts segmentToSend, stream *ThisStream, streamID int, playlistID string, w http.ResponseWriter, rc *http.ResponseController, streaming *bool, sentSegments map[string]bool) error {
	fileName := stream.Folder + fts.Filename
	file, err := bufferVFS.Open(fileName)
	if err != nil {
		debug := fmt.Sprintf("Buffer Open (%s)", fileName)
		showDebug(debug, 2)
		return err
	}
	defer file.Close()

	l, err := file.Stat()
	if err == nil {
		debug := fmt.Sprintf("Buffer Status:Send to client (%s)", fileName)
		showDebug(debug, 2)
		buffer := make([]byte, int(l.Size()))
		_, err = file.Read(buffer)
		if err == nil {
			if !*streaming {
				contentType := http.DetectContentType(buffer)
				w.Header().Set("Content-type", contentType)
				w.Header().Set("Content-Length", "0")
				w.Header().Set("Connection", "close")
				*streaming = true
			}
			if Settings.BufferClientTimeout > 0 {
				_ = rc.SetWriteDeadline(time.Now().Add(time.Duration(Settings.BufferClientTimeout) * time.Millisecond))
			}
			if _, errWrite := w.Write(buffer); errWrite != nil {
				killClientConnection(streamID, playlistID, false)
				return errWrite
			}
		}
	}

	// Mark as sent for this client
	sentSegments[fts.Filename] = true
	stream.OldSegments = append(stream.OldSegments, fts.Filename)

	// Update the shared SentCount
	updateSegmentSentCount(playlistID, streamID, fts.Filename)

	// Cleanup completed segments
	cleanupCompletedSegments(playlistID, streamID, stream.MD5)

	return nil
}

func killClientConnection(streamID int, playlistID string, force bool) {
	Lock.Lock()
	defer Lock.Unlock()

	if p, ok := BufferInformation.Load(playlistID); ok {
		var playlist *Playlist
		if pl, ok := p.(*Playlist); ok {
			playlist = pl
		} else {
			return
		}

		if force {
			delete(playlist.Streams, streamID)
			showInfo(fmt.Sprintf("Streaming Status:Playlist: %s - Tuner: %d / %d", playlist.PlaylistName, len(playlist.Streams), playlist.Tuner))
			return
		}

		if stream, ok := playlist.Streams[streamID]; ok {
			if c, ok := BufferClients.Load(playlistID + stream.MD5); ok {
				if clients, ok := c.(*ClientConnection); ok {
					clients.Connection--

					showInfo("Streaming Status:Client has terminated the connection")
					showInfo(fmt.Sprintf("Streaming Status:Channel: %s (Clients: %d)", stream.ChannelName, clients.Connection))

					if clients.Connection <= 0 {
						BufferClients.Delete(playlistID + stream.MD5)
						delete(playlist.Streams, streamID)
						delete(playlist.Clients, streamID)
						showInfo(fmt.Sprintf("Streaming Status:Channel: %s - No client is using this channel anymore. Streaming Server connection has ended", stream.ChannelName))
					}
				}
			}

			if len(playlist.Streams) == 0 {
				BufferInformation.Delete(playlistID)
				showInfo(fmt.Sprintf("Streaming Status:Playlist: %s - Tuner: 0 / %d", playlist.PlaylistName, playlist.Tuner))
			} else {
				showInfo(fmt.Sprintf("Streaming Status:Playlist: %s - Tuner: %d / %d", playlist.PlaylistName, len(playlist.Streams), playlist.Tuner))
			}
		}
	}
}

func clientConnection(stream ThisStream) (status bool) {
	status = true
	Lock.Lock()
	defer Lock.Unlock()

	if _, ok := BufferClients.Load(stream.PlaylistID + stream.MD5); !ok {
		status = false
	}
	return
}

func connectToStreamingServer(streamID int, playlistID string, ctx context.Context) {
	tracer := otel.Tracer("xteve/buffer")
	ctx, span := tracer.Start(ctx, "connectToStreamingServer")
	defer span.End()

	if p, ok := BufferInformation.Load(playlistID); ok {
		var playlist *Playlist
		if pl, ok := p.(*Playlist); ok {
			playlist = pl
			if stream, ok := playlist.Streams[streamID]; ok {
				span.SetAttributes(
					attribute.Int("streamID", streamID),
					attribute.String("playlistID", playlistID),
					attribute.String("channelName", stream.ChannelName),
					attribute.String("streamingURL", redactURL(stream.URL)),
					attribute.String("playlistName", stream.PlaylistName),
				)
			}
		} else {
			return
		}

		var timeOut = 0
		var tmpSegment = 1
		var tmpFolder = playlist.Streams[streamID].Folder

		defer func() {
			go func(folder string) {
				time.Sleep(60 * time.Second)
				debugMsg := fmt.Sprintf("Streaming Status:Remove temporary files (%s)", folder)
				showDebug(debugMsg, 1)

				debugMsg = fmt.Sprintf("Remove tmp folder:%s", folder)
				showDebug(debugMsg, 1)

				if err := bufferVFS.RemoveAll(getPlatformPath(folder)); err != nil {
					ShowError(err, 4005)
				}
			}(tmpFolder)
		}()

		var m3u8Segments []string
		var bandwidth BandwidthCalculation
		// Size of the Buffer
		var bufferSize = Settings.BufferSize
		var buffer = make([]byte, 1024*bufferSize)
		var stream ThisStream

		var addErrorToStream = func(err error) {
			if stream, ok := playlist.Streams[streamID]; ok {
				if c, ok := BufferClients.Load(playlistID + stream.MD5); ok {
					if clients, ok := c.(*ClientConnection); ok {
						clients.Error = err
					}
				}
			}
		}

		if err := bufferVFS.RemoveAll(getPlatformPath(tmpFolder)); err != nil {
			ShowError(err, 4005)
		}

		err := checkVFSFolder(tmpFolder, bufferVFS)
		if err != nil {
			ShowError(err, 0)
			addErrorToStream(err)
			return
		}

		// M3U8 Segments
		for {
			setupInitialStreamSegment(playlist, streamID, &timeOut)

			if len(m3u8Segments) > 30 {
				m3u8Segments = m3u8Segments[15:]
			}
			if timeOut >= 10 {
				return
			}

			stream = playlist.Streams[streamID]

			if !stream.Status {
				if strings.Contains(stream.URL, ".m3u8") {
					showInfo("Streaming Type:" + "[HLS / M3U8]")
				} else {
					showInfo("Streaming Type:" + "[TS]")
				}
				showInfo("Streaming URL:" + redactURL(stream.URL))
			}

			stream.TimeStart = time.Now()
			bandwidth.Start = stream.TimeStart
			bandwidth.Size = 0

			if err := processSegments(ctx, &stream, streamID, playlistID, tmpFolder, &tmpSegment, addErrorToStream, buffer, &bandwidth); err != nil {
				return
			}
		} // End for loop
	} // End of BufferInformation
}

func processSegments(ctx context.Context, stream *ThisStream, streamID int, playlistID string, tmpFolder string, tmpSegment *int, addErrorToStream func(error), buffer []byte, bandwidth *BandwidthCalculation) error {
	tracer := otel.Tracer("xteve/buffer")
	ctx, span := tracer.Start(ctx, "processSegments")
	defer span.End()
	span.SetAttributes(
		attribute.Int("streamID", streamID),
		attribute.String("playlistID", playlistID),
		attribute.String("tmpFolder", tmpFolder),
		attribute.String("stream.URL", redactURL(stream.URL)),
	)

	for {
		if !clientConnection(*stream) {
			return errors.New("client disconnected")
		}

		if len(stream.Segment) == 0 || len(stream.URL) == 0 {
			break
		}

		var segment = stream.Segment[0]
		var currentURL = strings.Trim(segment.URL, "\r\n")

		if len(currentURL) == 0 {
			break
		}

		shouldContinue, err := processStreamingServerResponse(ctx, stream, currentURL, streamID, playlistID, tmpFolder, tmpSegment, addErrorToStream, buffer, bandwidth)
		if err != nil {
			return err // Error processing means we should stop
		}
		if shouldContinue {
			continue // For redirects
		}

		if stream.StreamFinished && !stream.HLS {
			return errors.New("stream finished")
		}

		// Calculate the waiting time for the Download of the next Segment
		if stream.HLS {
			var sleep float64

			if segment.Duration > 0 {
				stream.TimeEnd = time.Now()
				stream.TimeDiff = stream.TimeEnd.Sub(stream.TimeStart).Seconds()

				sleep = max((segment.Duration-stream.TimeDiff)-(segment.Duration*0.25), 0)

				debug := fmt.Sprintf("HLS Status:Download time: %f s | Segment duration: %f s | Sleep: %f s Sequence: %d", stream.TimeDiff, segment.Duration, sleep, segment.Sequence)
				showDebug(debug, 1)

				if sleep > 0 {
					for i := 0.0; i < sleep*1000; i = i + 100 {
						_ = i
						time.Sleep(time.Duration(100) * time.Millisecond)

						if _, err := bufferVFS.Stat(stream.Folder); fsIsNotExistErr(err) {
							break
						}
					}
				}
			}
		}
		stream.Segment = stream.Segment[1:len(stream.Segment)]
	}
	return nil
}

func setupInitialStreamSegment(playlist *Playlist, streamID int, timeOut *int) {
	var segment Segment

	if len(playlist.Streams[streamID].Location) > 0 {
		segment.URL = playlist.Streams[streamID].Location
	} else {
		segment.URL = playlist.Streams[streamID].URL
	}

	segment.Duration = 0

	var stream = playlist.Streams[streamID]
	stream.Segment = []Segment{}
	stream.Segment = append(stream.Segment, segment)

	stream.HLS = false
	stream.Sequence = 0
	stream.NetworkBandwidth = Settings.M3U8AdaptiveBandwidthMBPS * 1e+6

	playlist.Streams[streamID] = stream

	*timeOut++
}

func processStreamingServerResponse(ctx context.Context, stream *ThisStream, currentURL string, streamID int, playlistID, tmpFolder string, tmpSegment *int, addErrorToStream func(error), buffer []byte, bandwidth *BandwidthCalculation) (bool, error) {
	tracer := otel.Tracer("xteve/buffer")
	ctx, span := tracer.Start(ctx, "processStreamingServerResponse")
	defer span.End()
	span.SetAttributes(
		attribute.String("currentURL", redactURL(currentURL)),
		attribute.Int("streamID", streamID),
		attribute.String("playlistID", playlistID),
		attribute.String("tmpFolder", tmpFolder),
	)

	debug := fmt.Sprintf("Connection to:%s", redactURL(currentURL))
	showDebug(debug, 2)

	var retries = 0
	// Jump for redirect (301 <---> 308)
	// Security: currentURL may come from an untrusted M3U/M3U8; a malformed URL
	// must not cause a nil-pointer panic (which would crash the whole process).
	req, err := http.NewRequestWithContext(ctx, "GET", currentURL, nil)
	if err != nil {
		err = redactError(err)
		ShowError(err, 0)
		addErrorToStream(err)
		return false, err
	}
	req.Header.Set("User-Agent", Settings.UserAgent)
	req.Header.Set("Connection", "close")
	req.Header.Set("Accept", "*/*")
	if stream.TotalBytesDownloaded > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", stream.TotalBytesDownloaded))
	}
	debugRequest(req)

	client := NewHTTPClient()

	resp, err := ConnectWithRetry(client, req)

	if err != nil {
		err = redactError(err)
		ShowError(err, 0)
		addErrorToStream(err)
		if resp != nil {
			resp.Body.Close()
		}
		return false, err
	}

	// If we requested a Range but the server ignored it (sent 200 instead of 206),
	// and we know it's a file of known length, we must manually skip bytes to avoid overlap.
	if resp.StatusCode == http.StatusOK && stream.TotalBytesDownloaded > 0 && resp.ContentLength > 0 {
		showInfo(fmt.Sprintf("Server ignored Range request, manually skipping %d bytes", stream.TotalBytesDownloaded))
		_, err = io.CopyN(io.Discard, resp.Body, stream.TotalBytesDownloaded)
		if err != nil {
			ShowError(err, 0)
			addErrorToStream(err)
			if resp != nil {
				resp.Body.Close()
			}
			return false, err
		}
	}

	// Check HTTP Status, in case of errors the stream is terminated
	var contentType = resp.Header.Get("Content-Type")

	// Read out information about the streaming server
	if !stream.Status {
		if len(stream.URLStreamingServer) == 0 {
			u, _ := url.Parse(currentURL)
			p, _ := url.Parse(currentURL)

			stream.URLScheme = u.Scheme
			stream.URLHost = u.Host
			stream.URLPath = p.Path
			stream.URLFile = path.Base(p.Path)

			stream.URLRedirect = fmt.Sprintf("%s://%s%s", stream.URLScheme, stream.URLHost, stream.URLPath)
			stream.URLStreamingServer = fmt.Sprintf("%s://%s", stream.URLScheme, stream.URLHost)
		}

		debug = fmt.Sprintf("Server URL:%s", stream.URLStreamingServer)
		showDebug(debug, 1)

		debug = fmt.Sprintf("Temp Folder:%s", tmpFolder)
		showDebug(debug, 1)

		showInfo("Streaming Status:" + "HTTP Response Status [" + strconv.Itoa(resp.StatusCode) + "] " + http.StatusText(resp.StatusCode))
		showInfo("Content Type:" + contentType)
	} else {
		debug = fmt.Sprintf("Content Type:%s", contentType)
		showDebug(debug, 2)
	}

	// Clean up Content Type
	if len(contentType) > 0 {
		var ct = strings.SplitN(contentType, ";", 2)
		contentType = strings.ToLower(ct[0])
	}

	switch contentType {
	// M3U8 Playlist
	case "application/x-mpegurl", "application/vnd.apple.mpegurl", "audio/mpegurl", "audio/x-mpegurl":
		var err error
		err = stream.handleHLSStream(ctx, resp, streamID, playlistID, tmpFolder, tmpSegment, addErrorToStream, currentURL, bandwidth)
		if err != nil {
			// handleHLSStream logs and adds errors, so we just need to return
			return false, err
		}
	// Video Stream (TS)
	case "video/mpeg", "video/mp4", "video/mp2t", "video/m2ts", "application/octet-stream", "binary/octet-stream", "application/mp2t", "video/x-matroska":
		var err error
		var isRedirect bool
		isRedirect, err = stream.handleTSStream(ctx, resp, streamID, playlistID, tmpFolder, tmpSegment, addErrorToStream, buffer, bandwidth, retries)
		if isRedirect {
			return true, nil
		}
		if err != nil {
			addErrorToStream(err)
			return false, err
		}
	// Unknown Format
	default:
		showInfo("Content Type:" + resp.Header.Get("Content-Type"))
		err = errors.New("streaming error")
		ShowError(err, 4003)

		addErrorToStream(err)
		resp.Body.Close()
		return false, err
	}

	resp.Body.Close()
	return false, nil
}

// maxPlaylistHops is the number of consecutive playlist-to-playlist fetches
// (e.g. master -> variant) allowed without any media segment being produced.
// It stops untrusted playlists that reference themselves or each other.
const maxPlaylistHops = 5

// Limit the playlist download size to 32MB to prevent DoS
var maxPlaylistDownloadSize int64 = 33554432

// Limit a single HLS segment to 64MB. Segments are fully buffered in memory
// (and possibly in the in-memory VFS), so an untrusted server must not be able
// to stream an unbounded body into a single segment.
var maxSegmentDownloadSize int64 = 67108864

// hlsSegmentRetryDelay is the pause between attempts to download an HLS
// segment. It is a variable only so tests can shorten it.
var hlsSegmentRetryDelay = time.Second

// readLimitedSegment reads an HLS segment body, failing if it exceeds
// maxSegmentDownloadSize.
func readLimitedSegment(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxSegmentDownloadSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxSegmentDownloadSize {
		return nil, fmt.Errorf("segment too large: exceeds %d bytes", maxSegmentDownloadSize)
	}
	return body, nil
}

func (stream *ThisStream) handleHLSStream(ctx context.Context, resp *http.Response, streamID int, playlistID, tmpFolder string, tmpSegment *int, addErrorToStream func(err error), currentURL string, bandwidth *BandwidthCalculation) error {
	tracer := otel.Tracer("xteve/buffer")
	ctx, span := tracer.Start(ctx, "handleHLSStream")
	defer span.End()
	span.SetAttributes(
		attribute.Int("streamID", streamID),
		attribute.String("playlistID", playlistID),
		attribute.String("tmpFolder", tmpFolder),
		attribute.String("currentURL", redactURL(currentURL)),
	)

	// Security: Check Content-Length to avoid starting download of obviously too large files
	if resp.ContentLength > maxPlaylistDownloadSize {
		err := fmt.Errorf("playlist too large: %d bytes (max: %d)", resp.ContentLength, maxPlaylistDownloadSize)
		ShowError(err, 4050)
		addErrorToStream(err)
		return err
	}

	// Security: Use LimitReader to enforce the size limit
	lr := io.LimitReader(resp.Body, maxPlaylistDownloadSize+1)
	body, err := io.ReadAll(lr)
	if err != nil {
		ShowError(err, 0)
		addErrorToStream(err)
		return err
	}

	if int64(len(body)) > maxPlaylistDownloadSize {
		err := fmt.Errorf("playlist too large: exceeds %d bytes", maxPlaylistDownloadSize)
		ShowError(err, 4050)
		addErrorToStream(err)
		return err
	}

	stream.PlaylistHops++
	if stream.PlaylistHops > maxPlaylistHops {
		err := fmt.Errorf("HLS playlist loop: %d playlist fetches without a media segment", stream.PlaylistHops)
		ShowError(err, 4050)
		addErrorToStream(err)
		return err
	}

	stream.Body = string(body)
	stream.HLS = true
	stream.M3U8URL = currentURL

	err = ParseM3U8(stream)
	if err != nil {
		ShowError(err, 4050)
		addErrorToStream(err)
		return err
	}

	if stream.HLS {
		client := NewHTTPClient()

		for _, segment := range stream.Segment {
			// Only media segments carry a duration; skip playlist entries
			// (the playlist being processed and selected variants).
			if segment.Duration <= 0 {
				continue
			}
			var body []byte
			var err error

			// Retry loop for the segment
			for retry := 0; retry < 3; retry++ {
				// Security: segment URLs come from an untrusted M3U8; reject
				// malformed URLs instead of dereferencing a nil request.
				req, reqErr := http.NewRequestWithContext(ctx, "GET", segment.URL, nil)
				if reqErr != nil {
					err = reqErr
					break
				}
				req.Header.Set("User-Agent", Settings.UserAgent)
				req.Header.Set("Connection", "close")
				req.Header.Set("Accept", "*/*")
				debugRequest(req)

				segResp, reqErr := ConnectWithRetry(client, req)
				if reqErr != nil {
					if segResp != nil {
						segResp.Body.Close()
					}
					err = reqErr
					time.Sleep(hlsSegmentRetryDelay) // Wait before retry
					continue
				}

				body, err = readLimitedSegment(segResp.Body)
				segResp.Body.Close() // Close body immediately after reading

				if err == nil {
					break // Success, exit retry loop
				}
				time.Sleep(hlsSegmentRetryDelay) // Wait before retry
			}

			if err != nil {
				err = redactError(err)
				ShowError(err, 0)
				addErrorToStream(err)
				continue // Skip this segment after retries fail
			}

			tmpFile := fmt.Sprintf("%s%d.ts", tmpFolder, *tmpSegment)
			bufferFile, err := bufferVFS.Create(tmpFile)
			if err != nil {
				// bufferFile is not usable when Create fails; do not Close it.
				addErrorToStream(err)
				return err
			}

			if _, err := bufferFile.Write(body); err != nil {
				ShowError(err, 0)
				addErrorToStream(err)
				bufferFile.Close()
				return err
			}
			bufferFile.Close()
			completeTSsegment(playlistID, streamID, stream, bandwidth, len(body), tmpFile, *tmpSegment)
			*tmpSegment++
		}
	}

	return nil
}

func processTSStreamPacketsVFS(parser *mpegts.Parser, packetBuf []byte, bufferFile avfs.File, fileSize *int, tmpFileSize int, playlistID string, streamID int, stream *ThisStream, bandwidth *BandwidthCalculation, tmpFile *string, tmpFolder string, tmpSegment *int, addErrorToStream func(err error), state *tsStreamState) (avfs.File, error) {
	for {
		err := parser.NextInto(packetBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			ShowError(err, 0)
			addErrorToStream(err)
			bufferFile.Close()
			return nil, err
		}

		// PCR tracking: eliminate the backward-overlap window that CDN
		// connection rotation produces, then resume from exactly where the
		// previous connection left off (not one PCR ahead of it).
		pcr, hasPCR := mpegts.ExtractPCR(packetBuf)
		if hasPCR {
			if state.skipUntilPCR > 0 && pcr >= state.skipUntilPCR {
				if pcr == state.skipUntilPCR {
					// Exact match: this PCR packet was already written, and so
					// were the non-PCR packets that followed it. Set a countdown
					// to skip all of them (1 for the PCR packet itself).
					state.skipPacketsAfterPCR = state.savedPacketsAfterLastPCR + 1
				}
				// pcr > skipUntilPCR: CDN resumed after our last PCR; this
				// packet is new data — no extra skipping needed.
				state.skipUntilPCR = 0
			}
			// Only update current-connection tracking once we are past the skip zone.
			if state.skipUntilPCR == 0 && state.skipPacketsAfterPCR == 0 {
				state.lastPCR = pcr
				state.packetsAfterLastPCR = 0
			}
		}
		// Honour the MPEG-TS discontinuity indicator: stop skipping so we
		// don't stall forever on an intentional encoder break.
		if packetBuf[3]&0x30 >= 0x20 && packetBuf[4] > 0 && packetBuf[5]&0x80 != 0 {
			state.skipUntilPCR = 0
			state.skipPacketsAfterPCR = 0
		}
		if state.skipUntilPCR > 0 {
			continue // still in the backward-overlap window
		}
		if state.skipPacketsAfterPCR > 0 {
			state.skipPacketsAfterPCR--
			continue // already-buffered tail of the previous connection
		}

		if _, err := bufferFile.Write(packetBuf); err != nil {
			ShowError(err, 0)
			addErrorToStream(err)
			bufferFile.Close()
			return nil, err
		}
		*fileSize += len(packetBuf)
		if !hasPCR {
			state.packetsAfterLastPCR++
		}

		if *fileSize >= tmpFileSize {
			bufferFile.Close()
			completeTSsegment(playlistID, streamID, stream, bandwidth, *fileSize, *tmpFile, *tmpSegment)
			*tmpSegment++

			*tmpFile = fmt.Sprintf("%s%d.ts", tmpFolder, *tmpSegment)

			if !clientConnection(*stream) {
				if err = bufferVFS.RemoveAll(stream.Folder); err != nil {
					ShowError(err, 4005)
				}
				return nil, errors.New("client connection lost")
			}

			newBufferFile, err := bufferVFS.Create(*tmpFile)
			if err != nil {
				addErrorToStream(err)
				return nil, err
			}
			bufferFile = newBufferFile
			*fileSize = 0
		}
	}
	return bufferFile, nil
}

// tsStreamState carries per-connection PCR tracking data through the packet
// writing loop.  Grouping the fields into a struct keeps the
// processTSStreamPacketsVFS signature from growing further.
type tsStreamState struct {
	// --- reconnect deduplication (initialised from the previous connection) ---

	// skipUntilPCR, when > 0, causes packets to be discarded until a
	// PCR-carrying packet is seen whose PCR value >= this threshold.
	skipUntilPCR int64
	// savedPacketsAfterLastPCR is the PacketsAfterLastPCR value from the
	// previous connection.  When an exact PCR match is found, this tells us
	// how many additional non-PCR packets were already written after that PCR
	// and must also be skipped on the new connection.
	savedPacketsAfterLastPCR int
	// skipPacketsAfterPCR is a countdown set when the last PCR is matched
	// exactly: it covers the PCR packet itself (1) plus every non-PCR packet
	// that followed it (savedPacketsAfterLastPCR).
	skipPacketsAfterPCR int

	// --- current-connection tracking (saved to stream at disconnect) ---

	// lastPCR is the PCR value of the most recent PCR-carrying packet written
	// to the buffer in this connection.
	lastPCR int64
	// packetsAfterLastPCR counts non-PCR packets written to the buffer since
	// lastPCR was updated.  Saved at disconnect so the next connection can
	// skip exactly those packets.
	packetsAfterLastPCR int
}

// shortLivedConnThreshold is the maximum connection duration below which an
// EOF is treated as an intentional server-side drop (e.g. a CDN that rotates
// connections every ~20 s) rather than a true end-of-stream. In that case we
// skip the retry sleep so the reconnect happens immediately.
const shortLivedConnThreshold = 60 * time.Second

// defaultStreamIdleReadTimeout is how long handleTSStream waits for any body
// bytes from the upstream server before aborting the read. Streams are
// long-lived, so this is an idle timeout, not a whole-request timeout.
const defaultStreamIdleReadTimeout = 30 * time.Second

// streamIdleReadTimeout is read at the start of each handleTSStream call.
// Tests may override it.
var streamIdleReadTimeout = defaultStreamIdleReadTimeout

// errStreamIdleTimeout is returned when no stream bytes arrive within streamIdleReadTimeout.
var errStreamIdleTimeout = errors.New("stream idle timeout: no data received from upstream")

func handleTSStreamError(err error, bufferFile avfs.File, fileSize int, retries *int, tmpFile string, tmpSegment *int, stream *ThisStream, playlistID string, streamID int, bandwidth *BandwidthCalculation, addErrorToStream func(err error), connectedAt time.Time) bool {
	if err != io.EOF {
		if Settings.StreamRetryEnabled && *retries < Settings.StreamMaxRetries {
			*retries++
			showInfo(fmt.Sprintf("Stream Read Error (%s). Retry %d/%d in %d seconds.", err.Error(), *retries, Settings.StreamMaxRetries, Settings.StreamRetryDelay))
			time.Sleep(time.Duration(Settings.StreamRetryDelay) * time.Second)
			if bufferFile != nil {
				bufferFile.Close()
			}
			return true
		}
		ShowError(err, 0)
		addErrorToStream(err)
	} else {
		// EOF reached - for live TV streams, the upstream server may
		// close the connection unexpectedly. Retry the connection
		// instead of treating it as a normal end of stream.
		if Settings.StreamRetryEnabled && *retries < Settings.StreamMaxRetries {
			// Save any partial segment before retrying
			if fileSize > 0 {
				completeTSsegment(playlistID, streamID, stream, bandwidth, fileSize, tmpFile, *tmpSegment)
				*tmpSegment++
			}
			*retries++
			// If the upstream closed after a very short time it is almost
			// certainly an intentional CDN-side connection rotation, not a
			// real end-of-stream. Skip the retry sleep so we reconnect
			// immediately and avoid a gap in the buffered output.
			connDuration := time.Since(connectedAt)
			if connDuration < shortLivedConnThreshold {
				showInfo(fmt.Sprintf("Stream EOF after %s (short-lived connection, reconnecting immediately). Retry %d/%d.", connDuration.Round(time.Millisecond), *retries, Settings.StreamMaxRetries))
			} else {
				showInfo(fmt.Sprintf("Stream EOF (upstream closed connection). Retry %d/%d in %d seconds.", *retries, Settings.StreamMaxRetries, Settings.StreamRetryDelay))
				time.Sleep(time.Duration(Settings.StreamRetryDelay) * time.Second)
			}
			if bufferFile != nil {
				bufferFile.Close()
			}
			return true
		}

		// No retries left or retries disabled - treat as normal end of stream
		if fileSize > 0 {
			segmentName := fmt.Sprintf("%d.ts", *tmpSegment)
			segmentInfo := SegmentInfo{Filename: segmentName, SentCount: 0}

			// Update the stream in BufferInformation
			if p, ok := BufferInformation.Load(playlistID); ok {
				if playlist, ok := p.(*Playlist); ok {
					if s, ok := playlist.Streams[streamID]; ok {
						s.CompletedSegments = append(s.CompletedSegments, segmentInfo)
						playlist.Streams[streamID] = s
						BufferInformation.Store(playlistID, playlist)
						*stream = s
					}
				}
			}
		}
	}
	if bufferFile != nil {
		bufferFile.Close()
	}

	stream.Status = true
	stream.StreamFinished = true

	if p, ok := BufferInformation.Load(playlistID); ok {
		if playlist, ok := p.(*Playlist); ok {
			if s, ok := playlist.Streams[streamID]; ok {
				s.Status = true
				s.StreamFinished = true
				playlist.Streams[streamID] = s
				BufferInformation.Store(playlistID, playlist)
			}
		}
	}

	return false
}

func (stream *ThisStream) handleTSStream(ctx context.Context, resp *http.Response, streamID int, playlistID, tmpFolder string, tmpSegment *int, addErrorToStream func(err error), buffer []byte, bandwidth *BandwidthCalculation, retries int) (bool, error) {
	tracer := otel.Tracer("xteve/buffer")
	_, span := tracer.Start(ctx, "handleTSStream")
	defer span.End()
	span.SetAttributes(
		attribute.Int("streamID", streamID),
		attribute.String("playlistID", playlistID),
		attribute.String("tmpFolder", tmpFolder),
	)

	var fileSize int
	var bufferSize = Settings.BufferSize
	var tmpFileSize = 1024 * bufferSize * 1
	var debug string
	var connectedAt = time.Now()

	// Initialise PCR tracking state from the previous connection so that the
	// backward-overlap window produced by CDN connection rotation is removed
	// and we resume from exactly where the last connection left off.
	state := &tsStreamState{
		skipUntilPCR:             stream.LastPCR,
		savedPacketsAfterLastPCR: stream.PacketsAfterLastPCR,
	}

	debug = fmt.Sprintf("Buffer Size:%d KB [SERVER CONNECTION]", len(buffer)/1024)
	showDebug(debug, 3)

	debug = fmt.Sprintf("Buffer Size:%d KB [CLIENT CONNECTION]", tmpFileSize/1024)
	showDebug(debug, 3)

	var tmpFile = fmt.Sprintf("%s%d.ts", tmpFolder, *tmpSegment)

	if !clientConnection(*stream) {
		resp.Body.Close()
		return false, nil
	}

	bufferFile, err := bufferVFS.Create(tmpFile)
	if err != nil {
		// bufferFile is not usable when Create fails; do not Close it.
		addErrorToStream(err)
		resp.Body.Close()
		return false, err
	}

	parser := mpegts.NewParser()
	packetBuf := make([]byte, mpegts.PacketSize)

	// Abort reads from an upstream that stops sending data, so the normal
	// error/retry path runs instead of holding the tuner slot forever.
	body := newIdleTimeoutReader(resp.Body, streamIdleReadTimeout, errStreamIdleTimeout)
	defer body.Close()
	var lastBufferingFile string
	for {
		if fileSize == 0 && tmpFile != lastBufferingFile {
			debug = fmt.Sprintf("Buffer Status:Buffering (%s)", tmpFile)
			showDebug(debug, 2)
			lastBufferingFile = tmpFile
		}

		n, err := body.Read(buffer)
		if n > 0 {
			stream.TotalBytesDownloaded += int64(n)
			if _, err := parser.Write(buffer[:n]); err != nil {
				ShowError(err, 0)
				addErrorToStream(err)
				bufferFile.Close()
				return false, err
			}

			bufferFile, err = processTSStreamPacketsVFS(parser, packetBuf, bufferFile, &fileSize, tmpFileSize, playlistID, streamID, stream, bandwidth, &tmpFile, tmpFolder, tmpSegment, addErrorToStream, state)
			if err != nil {
				return false, err
			}
		}

		if err != nil {
			// Persist the PCR position so the next connection can resume from
			// exactly where this one ended rather than the next PCR boundary.
			if state.lastPCR > 0 {
				stream.LastPCR = state.lastPCR
				stream.PacketsAfterLastPCR = state.packetsAfterLastPCR
			}
			return handleTSStreamError(err, bufferFile, fileSize, &retries, tmpFile, tmpSegment, stream, playlistID, streamID, bandwidth, addErrorToStream, connectedAt), nil // error is handled inside
		}
		retries = 0

		if !clientConnection(*stream) {
			bufferFile.Close()
			return false, nil
		}
	}
}

func (stream *ThisStream) switchBandwidth() (err error) {
	var dynamicStream DynamicStream
	var segment Segment

	bandwidth := slices.Collect(maps.Keys(stream.DynamicStream))
	slices.Sort(bandwidth)

	if len(bandwidth) == 0 {
		err = errors.New("M3U8 does not contain streaming URLs")
		return
	}

	for _, bw := range bandwidth {
		segment.StreamInf.Bandwidth = stream.DynamicStream[bw].Bandwidth

		dynamicStream = stream.DynamicStream[bandwidth[0]]

		if stream.NetworkBandwidth == 0 || bw > stream.NetworkBandwidth {
			break
		}
		dynamicStream = stream.DynamicStream[bw]
	}

	segment.URL = dynamicStream.URL
	segment.Duration = 0
	stream.Segment = append(stream.Segment, segment)

	return
}

// getSegmentsAndStatus safely retrieves the list of completed segments and the stream's finished status.
func getSegmentsAndStatus(playlistID string, streamID int) ([]SegmentInfo, bool, bool) {
	Lock.Lock()
	defer Lock.Unlock()

	p, ok := BufferInformation.Load(playlistID)
	if !ok {
		return nil, false, true // Playlist was removed
	}

	pl, ok := p.(*Playlist)
	if !ok {
		// This should not happen, indicates a type assertion error
		return nil, false, true
	}

	s, ok := pl.Streams[streamID]
	if !ok {
		return nil, false, true // Stream was removed
	}

	segmentsToProcess := make([]SegmentInfo, len(s.CompletedSegments))
	copy(segmentsToProcess, s.CompletedSegments)
	isStreamFinished := s.StreamFinished

	return segmentsToProcess, isStreamFinished, false
}

// updateSegmentSentCount safely increments the sent count of a segment.
func updateSegmentSentCount(playlistID string, streamID int, filename string) {
	Lock.Lock()
	defer Lock.Unlock()

	p, ok := BufferInformation.Load(playlistID)
	if !ok {
		return
	}

	pl, ok := p.(*Playlist)
	if !ok {
		return
	}

	if s, ok := pl.Streams[streamID]; ok {
		for i := range s.CompletedSegments {
			if s.CompletedSegments[i].Filename == filename {
				s.CompletedSegments[i].SentCount++
				pl.Streams[streamID] = s
				BufferInformation.Store(playlistID, pl)
				break
			}
		}
	}
}

// cleanupCompletedSegments safely removes segments that have been sent to all clients.
func cleanupCompletedSegments(playlistID string, streamID int, streamMD5 string) {
	Lock.Lock()
	defer Lock.Unlock()

	p, ok := BufferInformation.Load(playlistID)
	if !ok {
		return
	}

	pl, ok := p.(*Playlist)
	if !ok {
		return
	}

	if s, ok := pl.Streams[streamID]; ok {
		var numClients = 1
		if c, ok := BufferClients.Load(playlistID + streamMD5); ok {
			if clients, ok := c.(*ClientConnection); ok {
				numClients = clients.Connection
			}
		}

		var removeCount int
		for i, segInfo := range s.CompletedSegments {
			if segInfo.SentCount >= numClients {
				removeCount = i + 1
			} else {
				break
			}
		}

		if removeCount > 0 {
			s.CompletedSegments = s.CompletedSegments[removeCount:]
			pl.Streams[streamID] = s
			BufferInformation.Store(playlistID, pl)
		}
	}
}

func completeTSsegment(playlistID string, streamID int, stream *ThisStream, bandwidth *BandwidthCalculation, fileSize int, tmpFile string, tmpSegment int) {
	Lock.Lock()
	defer Lock.Unlock()

	bandwidth.Stop = time.Now()
	bandwidth.Size += fileSize
	bandwidth.TimeDiff = bandwidth.Stop.Sub(bandwidth.Start).Seconds()
	stream.NetworkBandwidth = int(float64(bandwidth.Size) / bandwidth.TimeDiff * 1000)

	debug := fmt.Sprintf("Buffer Status:Done (%s)", tmpFile)
	showDebug(debug, 2)

	// Add completed segment to the list
	segmentName := fmt.Sprintf("%d.ts", tmpSegment)
	segmentInfo := SegmentInfo{Filename: segmentName, SentCount: 0}

	if p, ok := BufferInformation.Load(playlistID); ok {
		if playlist, ok := p.(*Playlist); ok {
			if s, ok := playlist.Streams[streamID]; ok {
				s.CompletedSegments = append(s.CompletedSegments, segmentInfo)
				s.Status = true
				s.NetworkBandwidth = stream.NetworkBandwidth
				playlist.Streams[streamID] = s
				BufferInformation.Store(playlistID, playlist)
				prevLastPCR := stream.LastPCR
				prevPacketsAfterLastPCR := stream.PacketsAfterLastPCR
				*stream = s
				stream.LastPCR = prevLastPCR
				stream.PacketsAfterLastPCR = prevPacketsAfterLastPCR
				stream.PlaylistHops = 0
			}
		}
	}
}

func getTuner(id, playlistType string) (tuner int) {
	switch Settings.Buffer {
	case "-":
		tuner = Settings.Tuner
	case "xteve":
		i, err := strconv.Atoi(getProviderParameter(id, playlistType, "tuner"))
		if err == nil {
			tuner = i
		} else {
			ShowError(err, 0)
			tuner = 1
		}
	}
	return
}

func initBufferVFS(virtual bool) {
	if virtual {
		bufferVFS = memfs.New()
	} else {
		bufferVFS = osfs.New()
	}
}

func debugRequest(req *http.Request) {
	var debugLevel = 3

	if System.Flag.Debug < debugLevel {
		return
	}

	var debug string

	fmt.Println()
	debug = "Request:* * * * * * BEGIN HTTP(S) REQUEST * * * * * * "
	showDebug(debug, debugLevel)

	debug = fmt.Sprintf("Method:%s", req.Method)
	showDebug(debug, debugLevel)

	debug = fmt.Sprintf("Proto:%s", req.Proto)
	showDebug(debug, debugLevel)

	debug = fmt.Sprintf("URL:%s", redactURL(req.URL.String()))
	showDebug(debug, debugLevel)

	for name, headers := range req.Header {
		name = strings.ToLower(name)

		for _, h := range headers {
			debug = fmt.Sprintf("Header:%v: %v", name, h)
			showDebug(debug, debugLevel)
		}
	}

	debug = "Request:* * * * * * END HTTP(S) REQUEST * * * * * *"
	showDebug(debug, debugLevel)
}

func debugResponse(resp *http.Response) {
	var debugLevel = 3

	if System.Flag.Debug < debugLevel {
		return
	}

	var debug string

	fmt.Println()

	debug = "Response:* * * * * * BEGIN RESPONSE * * * * * * "
	showDebug(debug, debugLevel)

	debug = fmt.Sprintf("Proto:%s", resp.Proto)
	showDebug(debug, debugLevel)

	debug = fmt.Sprintf("Status Code:%d", resp.StatusCode)
	showDebug(debug, debugLevel)

	debug = fmt.Sprintf("Status Text:%s", http.StatusText(resp.StatusCode))
	showDebug(debug, debugLevel)

	for key, value := range resp.Header {
		switch fmt.Sprintf("%T", value) {
		case "[]string":
			debug = fmt.Sprintf("Header:%v: %s", key, strings.Join(value, " "))
		default:
			debug = fmt.Sprintf("Header:%v: %v", key, value)
		}
		showDebug(debug, debugLevel)
	}

	debug = "Pesponse:* * * * * * END RESPONSE * * * * * * "
	showDebug(debug, debugLevel)
}
