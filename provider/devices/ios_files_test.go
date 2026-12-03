package devices

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestIOSUploadDestination(t *testing.T) {
	testCases := map[string]string{
		"photo.jpg":        IOSUploadDestinationPhotos,
		"PHOTO.JPEG":       IOSUploadDestinationPhotos,
		"image.heic":       IOSUploadDestinationPhotos,
		"clip.MOV":         IOSUploadDestinationPhotos,
		"clip.mp4":         IOSUploadDestinationPhotos,
		"report.pdf":       IOSUploadDestinationFiles,
		"archive.tar.gz":   IOSUploadDestinationFiles,
		"no-extension":     IOSUploadDestinationFiles,
		"picture.jpg.json": IOSUploadDestinationFiles,
	}
	for fileName, expectedDestination := range testCases {
		if destination := iosUploadDestination(fileName); destination != expectedDestination {
			t.Errorf("iosUploadDestination(%q) = %q, want %q", fileName, destination, expectedDestination)
		}
	}
}

// writeTestUploadFile creates a local file standing in for one received by the provider.
func writeTestUploadFile(t *testing.T, content string) string {
	t.Helper()
	localFilePath := filepath.Join(t.TempDir(), "upload-123")
	if err := os.WriteFile(localFilePath, []byte(content), 0644); err != nil {
		t.Fatalf("could not write test file: %v", err)
	}
	return localFilePath
}

func TestSendFileToGadsIOSApp(t *testing.T) {
	t.Run("document goes to the files endpoint with its size and name", func(t *testing.T) {
		var receivedPath, receivedName, receivedBody string
		var receivedContentLength int64
		appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			receivedPath = r.URL.Path
			receivedName = r.URL.Query().Get("name")
			receivedContentLength = r.ContentLength
			body, _ := io.ReadAll(r.Body)
			receivedBody = string(body)
			w.Write([]byte(`{"name": "my report (2).pdf", "size": 11}`))
		}))
		defer appServer.Close()

		result, err := sendFileToGadsIOSApp(context.Background(), appServer.URL, writeTestUploadFile(t, "hello world"), "my report.pdf")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if receivedPath != "/files" || receivedName != "my report.pdf" {
			t.Errorf("app got %s?name=%s, want /files?name=my report.pdf", receivedPath, receivedName)
		}
		if receivedContentLength != 11 || receivedBody != "hello world" {
			t.Errorf("app got %d bytes %q, want the 11 byte file content", receivedContentLength, receivedBody)
		}
		expected := IOSFileUploadResult{Name: "my report (2).pdf", Destination: IOSUploadDestinationFiles, Size: 11}
		if result != expected {
			t.Errorf("result = %+v, want %+v", result, expected)
		}
	})

	t.Run("photo goes to the media endpoint", func(t *testing.T) {
		var receivedPath string
		appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			receivedPath = r.URL.Path
			io.Copy(io.Discard, r.Body)
			w.Write([]byte(`{"assetId": "ABC/L0/001", "name": "photo.jpg", "type": "image", "size": 4}`))
		}))
		defer appServer.Close()

		result, err := sendFileToGadsIOSApp(context.Background(), appServer.URL, writeTestUploadFile(t, "jpeg"), "photo.jpg")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if receivedPath != "/media" {
			t.Errorf("app got %s, want /media", receivedPath)
		}
		if result.Destination != IOSUploadDestinationPhotos || result.Name != "photo.jpg" {
			t.Errorf("result = %+v, want photo.jpg saved to photos", result)
		}
	})

	t.Run("media rejected by Photos is saved to the Files app instead", func(t *testing.T) {
		var requestedPaths []string
		var filesBody string
		appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestedPaths = append(requestedPaths, r.URL.Path)
			body, _ := io.ReadAll(r.Body)
			if r.URL.Path == "/media" {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				w.Write([]byte(`{"error": "invalid_video", "message": "The video is not playable on this device (use H.264 or HEVC in MP4/MOV)."}`))
				return
			}
			filesBody = string(body)
			w.Write([]byte(`{"name": "recording.mov", "size": 9}`))
		}))
		defer appServer.Close()

		result, err := sendFileToGadsIOSApp(context.Background(), appServer.URL, writeTestUploadFile(t, "quicktime"), "recording.mov")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(requestedPaths) != 2 || requestedPaths[0] != "/media" || requestedPaths[1] != "/files" {
			t.Errorf("app got requests %v, want /media then /files", requestedPaths)
		}
		// The whole file has to be sent again, not what was left of the first attempt
		if filesBody != "quicktime" {
			t.Errorf("files endpoint got %q, want the full file content", filesBody)
		}
		expected := IOSFileUploadResult{
			Name:            "recording.mov",
			Destination:     IOSUploadDestinationFiles,
			Size:            9,
			PhotosRejection: "The video is not playable on this device (use H.264 or HEVC in MP4/MOV).",
		}
		if result != expected {
			t.Errorf("result = %+v, want %+v", result, expected)
		}
	})

	t.Run("a document rejected by the Files app is not retried", func(t *testing.T) {
		requestCount := 0
		appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount++
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusInsufficientStorage)
			w.Write([]byte(`{"error": "insufficient_storage", "message": "Not enough free space."}`))
		}))
		defer appServer.Close()

		_, err := sendFileToGadsIOSApp(context.Background(), appServer.URL, writeTestUploadFile(t, "pdf"), "report.pdf")
		if err == nil || requestCount != 1 {
			t.Errorf("got err=%v after %d requests, want an error after a single request", err, requestCount)
		}
	})

	t.Run("app error is returned with its code and message", func(t *testing.T) {
		appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error": "photos_not_authorized", "message": "Photos access not granted in the app."}`))
		}))
		defer appServer.Close()

		_, err := sendFileToGadsIOSApp(context.Background(), appServer.URL, writeTestUploadFile(t, "jpeg"), "photo.jpg")
		var appError *GadsIOSAppError
		if !errors.As(err, &appError) {
			t.Fatalf("expected a GadsIOSAppError, got %v", err)
		}
		if appError.StatusCode != http.StatusForbidden || appError.Code != "photos_not_authorized" || appError.Message != "Photos access not granted in the app." {
			t.Errorf("unexpected app error: %+v", appError)
		}
	})
}
