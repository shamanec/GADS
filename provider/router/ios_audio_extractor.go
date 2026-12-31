/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package router

// iOS audio path: the GADS broadcast extension serves app audio on device port 8766
// (forwarded to device.AudioPort), with the same framing as its H.264 stream:
// [4B payload length BE][8B PTS µs BE][PCM]. The PCM is 48kHz mono int16 LE, 1920 bytes
// (960 samples, 20ms) per frame, sent at real-time rate with silence filling the gaps.

import (
	"GADS/common/models"
	"GADS/provider/logger"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	iosAudioHeaderSize = 12
	iosAudioFrameBytes = opusFrameSamples * 2
	// Guards against allocating huge buffers if the stream ever gets out of sync
	iosAudioMaxPayloadBytes = 64 * 1024
	// The forward accepts the connection even when nothing listens on the device port,
	// then closes it. That happens while the broadcast is (re)starting, so the first
	// frame is retried for a while before giving up.
	iosAudioFirstFrameTimeout = 10 * time.Second
	iosAudioRetryDelay        = 250 * time.Millisecond
)

// NewPCMAudioExtractorIOS connects to the broadcast extension's audio port and produces
// Opus-encoded frames on the audio channel.
func NewPCMAudioExtractorIOS(device *models.DBDevice) (*PCMAudioExtractor, error) {
	ctx, cancel := context.WithCancel(context.Background())

	encoder, err := newOpusEncoder()
	if err != nil {
		cancel()
		return nil, err
	}

	extractor := &PCMAudioExtractor{
		device:       device,
		audioChannel: make(chan AudioFrame, 30),
		ctx:          ctx,
		cancel:       cancel,
		encoder:      encoder,
	}

	go extractor.extractAudioFramesIOS("localhost:" + device.AudioPort)

	return extractor, nil
}

// connectIOSAudio dials the audio port and reads the first frame header, redialing
// while the broadcast extension is not serving yet. It returns the connection and the
// header of its first frame.
func (e *PCMAudioExtractor) connectIOSAudio(address string) (net.Conn, []byte, error) {
	header := make([]byte, iosAudioHeaderSize)
	deadline := time.Now().Add(iosAudioFirstFrameTimeout)
	var lastErr error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err == nil {
			// The extension starts sending as soon as a client connects, so a connection
			// that stays silent for this long is as good as closed
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			_, err = io.ReadFull(conn, header)
			if err == nil {
				conn.SetReadDeadline(time.Time{})
				return conn, header, nil
			}
			conn.Close()
		}
		lastErr = err

		select {
		case <-e.ctx.Done():
			return nil, nil, e.ctx.Err()
		case <-time.After(iosAudioRetryDelay):
		}
	}
	return nil, nil, fmt.Errorf("no audio from the broadcast extension at %s after %v - %w", address, iosAudioFirstFrameTimeout, lastErr)
}

// extractAudioFramesIOS reads PCM frames from the broadcast extension, encodes them to
// Opus and sends them to the audio channel.
func (e *PCMAudioExtractor) extractAudioFramesIOS(address string) {
	defer close(e.audioChannel)

	conn, header, err := e.connectIOSAudio(address)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.ProviderLogger.LogErrorf("stream_webrtc", "iOS audio unavailable for device %s: %v", e.device.UDID, err)
		}
		return
	}
	defer conn.Close()

	// Close unblocks the reads below by closing conn
	e.mu.Lock()
	if e.ctx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.conn = conn
	e.mu.Unlock()

	logger.ProviderLogger.LogInfof("stream_webrtc", "Connected to iOS audio stream at %s for device %s", address, e.device.UDID)

	frameCount := 0
	opusData := make([]byte, 4000) // Max Opus frame size
	for {
		payloadLength := binary.BigEndian.Uint32(header[0:4])
		pts := int64(binary.BigEndian.Uint64(header[4:12]))
		if payloadLength == 0 || payloadLength > iosAudioMaxPayloadBytes {
			logger.ProviderLogger.LogErrorf("stream_webrtc", "iOS audio frame with invalid length %d for device %s, stopping audio", payloadLength, e.device.UDID)
			return
		}

		pcmData := make([]byte, payloadLength)
		if _, err := io.ReadFull(conn, pcmData); err != nil {
			e.logIOSAudioReadError(err)
			return
		}

		// The extension always sends whole Opus frames; anything else is skipped
		if payloadLength == iosAudioFrameBytes {
			encodedLength, err := e.encoder.Encode(decodePCMToInt16(pcmData), opusData)
			if err != nil {
				logger.ProviderLogger.LogErrorf("stream_webrtc", "iOS Opus encoding failed for device %s: %v", e.device.UDID, err)
			} else {
				frameCount++
				audioFrame := AudioFrame{
					Data: append([]byte(nil), opusData[:encodedLength]...),
					PTS:  pts,
				}
				select {
				case e.audioChannel <- audioFrame:
				case <-e.ctx.Done():
					return
				default:
					logger.ProviderLogger.LogWarnf("stream_webrtc", "Dropped iOS audio frame #%d for device %s (channel full)", frameCount, e.device.UDID)
				}
			}
		} else {
			logger.ProviderLogger.LogWarnf("stream_webrtc", "Skipping iOS audio frame of %d bytes (want %d) for device %s", payloadLength, iosAudioFrameBytes, e.device.UDID)
		}

		if _, err := io.ReadFull(conn, header); err != nil {
			e.logIOSAudioReadError(err)
			return
		}
	}
}

// logIOSAudioReadError logs a read failure unless the stream simply ended or was closed.
func (e *PCMAudioExtractor) logIOSAudioReadError(err error) {
	if e.ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		logger.ProviderLogger.LogInfof("stream_webrtc", "iOS audio stream ended for device %s", e.device.UDID)
		return
	}
	logger.ProviderLogger.LogErrorf("stream_webrtc", "Error reading iOS audio stream for device %s: %v", e.device.UDID, err)
}
