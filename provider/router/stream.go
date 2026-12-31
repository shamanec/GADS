/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package router

import (
	"GADS/provider/logger"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"GADS/provider/devices"

	"github.com/gin-gonic/gin"
	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
)

func AndroidStreamProxy(c *gin.Context) {
	udid := c.Param("udid")
	platDev, deviceFound := devices.DevManager.Get(udid)
	if !deviceFound {
		logger.ProviderLogger.LogErrorf("AndroidStreamProxy", "Device with UDID `%s` not found", udid)
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	rcDev, isRcDevice := platDev.(devices.RemoteControllable)
	if !isRcDevice {
		logger.ProviderLogger.LogErrorf("AndroidStreamProxy", "Device `%s` does not support streaming", udid)
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	conn, _, _, err := ws.UpgradeHTTP(c.Request, c.Writer)
	if err != nil {
		logger.ProviderLogger.LogErrorf("AndroidStreamProxy", "Failed upgrading http to ws for device `%s` - %s", udid, err)
		return
	}
	defer conn.Close()

	u := url.URL{Scheme: "ws", Host: "localhost:" + rcDev.GetStreamPort(), Path: ""}
	destConn, _, _, err := ws.DefaultDialer.Dial(context.Background(), u.String())
	if err != nil {
		logger.ProviderLogger.LogErrorf("AndroidStreamProxy", "Failed connecting to device `%s` stream port - %s", udid, err)
		return
	}
	defer destConn.Close()

	// Read messages(jpegs) from the device streaming websocket server
	// And send them to the provider websocket client
	for {
		data, code, err := wsutil.ReadServerData(destConn)
		if err != nil {
			logger.ProviderLogger.LogErrorf("AndroidStreamProxy", "Failed reading data from device `%s` ws conn - %s", udid, err)
			return
		}

		err = wsutil.WriteServerMessage(conn, code, data)
		if err != nil {
			logger.ProviderLogger.LogErrorf("AndroidStreamProxy", "Failed writing data to provider ws connection for device `%s` - %s", udid, err)
			return
		}
	}
}

func AndroidStreamMJPEG(c *gin.Context) {
	c.Header("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	c.Writer.WriteHeader(http.StatusOK)
	c.Deadline()

	udid := c.Param("udid")
	platDev, deviceFound := devices.DevManager.Get(udid)
	if !deviceFound {
		logger.ProviderLogger.LogErrorf("AndroidStreamMJPEG", "Device with UDID `%s` not found", udid)
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	rcDev, isRcDevice := platDev.(devices.RemoteControllable)
	if !isRcDevice {
		logger.ProviderLogger.LogErrorf("AndroidStreamMJPEG", "Device `%s` does not support streaming", udid)
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	u := url.URL{Scheme: "ws", Host: "localhost:" + rcDev.GetStreamPort(), Path: ""}
	conn, _, _, err := ws.DefaultDialer.Dial(context.Background(), u.String())
	if err != nil {
		logger.ProviderLogger.LogErrorf("AndroidStreamProxy", "Failed connecting to device `%s` stream port - %s", udid, err)
		return
	}
	defer conn.Close()

	// Read messages(jpegs) from the device streaming websocket server
	// And send them to the provider websocket client
	for {
		data, _, err := wsutil.ReadServerData(conn)
		if err != nil {
			logger.ProviderLogger.LogErrorf("AndroidStreamProxy", "Failed reading data from device `%s` ws conn - %s", udid, err)
			return
		}

		// The viewer went away. Writing would still succeed for a while - the tunnel
		// buffers what nobody reads anymore - so stop on the request context instead
		// of waiting for a write to fail
		if c.Request.Context().Err() != nil {
			return
		}

		// Write the boundary and content type for each frame
		_, err = c.Writer.Write([]byte("\r\n--frame\r\nContent-Type: image/jpeg\r\n\r\n"))
		if err != nil {
			break
		}

		// Write the image to the response
		_, err = c.Writer.Write(data)
		if err != nil {
			break
		}

		// Flush the response writer to ensure the client receives the frame immediately
		c.Writer.Flush()
	}
}

// broadcastMJPEGStream is an open connection to the MJPEG stream the broadcast
// extension of the GADS iOS app serves. Close it when done.
type broadcastMJPEGStream struct {
	response *http.Response
	frames   *multipart.Reader
}

func (s *broadcastMJPEGStream) Close() {
	s.response.Body.Close()
}

// nextFrame returns the next JPEG of the stream.
func (s *broadcastMJPEGStream) nextFrame() ([]byte, error) {
	part, err := s.frames.NextPart()
	if err != nil {
		return nil, err
	}
	return io.ReadAll(part)
}

// openBroadcastMJPEGStream opens the broadcast MJPEG stream of the iOS device with
// the given UDID, using its current stream settings. When the stream cannot be opened
// it returns the HTTP status to answer the client with, along with the error.
func openBroadcastMJPEGStream(ctx context.Context, udid string) (*broadcastMJPEGStream, int, error) {
	platDev, deviceFound := devices.DevManager.Get(udid)
	if !deviceFound {
		return nil, http.StatusNotFound, fmt.Errorf("device with UDID `%s` not found", udid)
	}
	iosDev, isIOSDevice := platDev.(*devices.IOSDevice)
	if !isIOSDevice {
		return nil, http.StatusBadRequest, fmt.Errorf("device `%s` is not an iOS device", udid)
	}

	if err := iosDev.EnsureBroadcastStreaming(); err != nil {
		return nil, http.StatusServiceUnavailable, err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, iosDev.BroadcastMJPEGURL(), nil)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("failed to create the MJPEG stream request - %w", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("failed to connect to the MJPEG stream - %w", err)
	}

	// The broadcast extension answers errors in plain text: 400 for stream options it
	// does not accept and 503 when it already serves as many viewers as it allows
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		errorText, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
		clientStatus := http.StatusBadGateway
		if response.StatusCode == http.StatusServiceUnavailable {
			clientStatus = http.StatusServiceUnavailable
		}
		return nil, clientStatus, fmt.Errorf("the MJPEG stream answered %d - %s", response.StatusCode, strings.TrimSpace(string(errorText)))
	}

	mediaType, params, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
		response.Body.Close()
		return nil, http.StatusBadGateway, fmt.Errorf("the MJPEG stream is not multipart (Content-Type %q)", response.Header.Get("Content-Type"))
	}
	// Tolerate a boundary declared with the leading dashes of its delimiter lines
	boundary := strings.TrimPrefix(params["boundary"], "--")

	return &broadcastMJPEGStream{
		response: response,
		frames:   multipart.NewReader(response.Body, boundary),
	}, http.StatusOK, nil
}

// IOSStreamMJPEG relays the broadcast MJPEG stream of an iOS device as an HTTP
// multipart MJPEG stream.
func IOSStreamMJPEG(c *gin.Context) {
	udid := c.Param("udid")
	stream, errorStatus, err := openBroadcastMJPEGStream(c.Request.Context(), udid)
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_stream", "Failed to open the MJPEG stream of device `%s` - %s", udid, err)
		c.String(errorStatus, err.Error())
		return
	}
	defer stream.Close()

	c.Header("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	c.Writer.WriteHeader(http.StatusOK)

	for {
		jpegFrame, err := stream.nextFrame()
		if err != nil {
			if err != io.EOF && c.Request.Context().Err() == nil {
				logger.ProviderLogger.LogWarnf("ios_stream", "The MJPEG stream of device `%s` ended - %s", udid, err)
			}
			return
		}
		if _, err := c.Writer.Write([]byte("\r\n--frame\r\nContent-Type: image/jpeg\r\n\r\n")); err != nil {
			return
		}
		if _, err := c.Writer.Write(jpegFrame); err != nil {
			return
		}
		// Flush so the client receives the frame immediately
		c.Writer.Flush()
	}
}

// IOSStreamProxy relays the broadcast MJPEG stream of an iOS device over a websocket,
// one binary message per JPEG frame.
func IOSStreamProxy(c *gin.Context) {
	udid := c.Param("udid")
	// The websocket outlives the request context once the connection is upgraded, so
	// the stream is tied to a context of its own and closed when the relay ends
	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()

	// Opened before the upgrade so a stream that cannot be opened is answered with
	// its HTTP status instead of a websocket that closes right away
	stream, errorStatus, err := openBroadcastMJPEGStream(streamCtx, udid)
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_stream", "Failed to open the MJPEG stream of device `%s` - %s", udid, err)
		c.String(errorStatus, err.Error())
		return
	}
	defer stream.Close()

	conn, _, _, err := ws.UpgradeHTTP(c.Request, c.Writer)
	if err != nil {
		logger.ProviderLogger.LogErrorf("ios_stream", "Failed upgrading http to ws for device `%s` - %s", udid, err)
		return
	}
	defer conn.Close()

	for {
		jpegFrame, err := stream.nextFrame()
		if err != nil {
			if err != io.EOF {
				logger.ProviderLogger.LogWarnf("ios_stream", "The MJPEG stream of device `%s` ended - %s", udid, err)
			}
			return
		}
		if err := wsutil.WriteServerBinary(conn, jpegFrame); err != nil {
			return
		}
	}
}
