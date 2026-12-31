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
	"fmt"
	"time"

	"github.com/pion/webrtc/v3"
	"github.com/pion/webrtc/v3/pkg/media"
)

// addOpusAudioTrack creates an Opus track and adds it to the peer connection. It has to
// be added before SDP negotiation so the answer advertises it.
func addOpusAudioTrack(peerConnection *webrtc.PeerConnection, streamID string) (*webrtc.TrackLocalStaticSample, error) {
	audioTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus},
		"audio",
		streamID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create audio track: %w", err)
	}

	audioRtpSender, err := peerConnection.AddTrack(audioTrack)
	if err != nil {
		return nil, fmt.Errorf("failed to add audio track: %w", err)
	}

	// RTCP packets have to be read for the interceptors to work
	go func() {
		rtcpBuf := make([]byte, 1500)
		for {
			if _, _, rtcpErr := audioRtpSender.Read(rtcpBuf); rtcpErr != nil {
				return
			}
		}
	}()

	return audioTrack, nil
}

// writeAudioFramesToTrack writes the Opus frames of the extractor to the WebRTC track
// until the extractor stops or a write fails.
func writeAudioFramesToTrack(audioExtractor *PCMAudioExtractor, audioTrack *webrtc.TrackLocalStaticSample, udid string) {
	frameCount := 0
	// Fixed duration: 960 samples @ 48kHz = exactly 20ms per Opus frame.
	// Using a constant ensures uniform RTP timestamps, preventing jitter on the receiver.
	// Both platforms send frames at real-time rate, filling gaps with silence.
	const frameDuration = 20 * time.Millisecond

	logger.ProviderLogger.LogInfo("webrtc_session", "Starting audio streaming for device "+udid)

	for audioFrame := range audioExtractor.GetAudioChannel() {
		frameCount++

		if err := audioTrack.WriteSample(media.Sample{
			Data:     audioFrame.Data,
			Duration: frameDuration,
		}); err != nil {
			logger.ProviderLogger.LogErrorf("webrtc_session", "Error writing audio sample for device %s: %v", udid, err)
			return
		}

		if frameCount == 1 {
			logger.ProviderLogger.LogInfof("webrtc_session", "First audio frame written to WebRTC track for device %s (size: %d bytes)", udid, len(audioFrame.Data))
		}
		if frameCount%100 == 0 {
			logger.ProviderLogger.LogDebugf("webrtc_session", "Sent audio frame #%d for device %s", frameCount, udid)
		}
	}

	logger.ProviderLogger.LogInfof("webrtc_session", "Audio track writing stopped for device %s", udid)
}
