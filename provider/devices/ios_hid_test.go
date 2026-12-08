/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package devices

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"GADS/common/models"

	"github.com/Masterminds/semver"
	"github.com/danielpaulus/go-ios/ios"
)

func TestHIDControlUsable(t *testing.T) {
	tests := []struct {
		name              string
		interactionMethod string
		osVersion         *semver.Version
		supportsRSD       bool
		wantUsable        bool
	}{
		{"hid on iOS 18 with tunnel", models.InteractionMethodHID, semver.MustParse("18.0.0"), true, true},
		{"hid on iOS 26 with tunnel", models.InteractionMethodHID, semver.MustParse("26.1.0"), true, true},
		{"wda selected", models.InteractionMethodWDA, semver.MustParse("18.0.0"), true, false},
		{"nothing selected", "", semver.MustParse("18.0.0"), true, false},
		{"hid below iOS 18", models.InteractionMethodHID, semver.MustParse("17.6.1"), true, false},
		{"hid without tunnel", models.InteractionMethodHID, semver.MustParse("18.0.0"), false, false},
		{"hid with unknown version", models.InteractionMethodHID, nil, true, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			usable, unusableReason := hidControlUsable(test.interactionMethod, test.osVersion, test.supportsRSD)
			if usable != test.wantUsable {
				t.Fatalf("usable = %v, want %v", usable, test.wantUsable)
			}
			if usable == (unusableReason != "") {
				t.Fatalf("usable = %v but reason = %q", usable, unusableReason)
			}
		})
	}
}

func TestHIDTypeOperations(t *testing.T) {
	longRun := strings.Repeat("a", hidMaximumTypedCharacters+1)
	tests := []struct {
		name string
		text string
		want []hidTypeOperation
	}{
		{"empty", "", nil},
		{"ascii is typed", "Hello, World!\n", []hidTypeOperation{{hidTypeOperationType, "Hello, World!\n"}}},
		{"unicode is pasted whole", "héllo", []hidTypeOperation{{hidTypeOperationPaste, "héllo"}}},
		{"long run is pasted", longRun, []hidTypeOperation{{hidTypeOperationPaste, longRun}}},
		{"backspaces split runs", "ab\b\bc", []hidTypeOperation{
			{hidTypeOperationType, "ab"},
			{kind: hidTypeOperationBackspace},
			{kind: hidTypeOperationBackspace},
			{hidTypeOperationType, "c"},
		}},
		{"only a backspace", "\b", []hidTypeOperation{{kind: hidTypeOperationBackspace}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := hidTypeOperations(test.text)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("hidTypeOperations(%q) = %+v, want %+v", test.text, got, test.want)
			}
		})
	}
}

func TestHIDDragSteps(t *testing.T) {
	tests := []struct {
		duration time.Duration
		want     int
	}{
		{10 * time.Millisecond, hidMinimumDragSteps},
		{160 * time.Millisecond, 10},
		{5 * time.Second, 30},
	}
	for _, test := range tests {
		if got := hidDragSteps(test.duration); got != test.want {
			t.Errorf("hidDragSteps(%v) = %d, want %d", test.duration, got, test.want)
		}
	}
}

func TestNormalizeHIDCoordinates(t *testing.T) {
	device := &IOSDevice{}
	device.DBDevice.ScreenWidth = "390"
	device.DBDevice.ScreenHeight = "844"

	normalizedX, normalizedY, err := device.NormalizeHIDCoordinates(195, 844)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if normalizedX != 32768 || normalizedY != 65535 {
		t.Fatalf("got (%d, %d), want (32768, 65535)", normalizedX, normalizedY)
	}

	device.DBDevice.ScreenHeight = ""
	if _, _, err := device.NormalizeHIDCoordinates(1, 1); err == nil {
		t.Fatal("expected an error for a device without a screen height")
	}
}

// fakePasteboardService records calls and fails on demand.
type fakePasteboardService struct {
	text    string
	failing bool
	closed  bool
}

func (f *fakePasteboardService) SetText(text string) error {
	if f.failing {
		return errors.New("pasteboard failure")
	}
	f.text = text
	return nil
}

func (f *fakePasteboardService) GetText() (string, bool, error) {
	if f.failing {
		return "", false, errors.New("pasteboard failure")
	}
	return f.text, true, nil
}

func (f *fakePasteboardService) Close() error {
	f.closed = true
	return nil
}

func TestPasteboardControllerReopensAfterError(t *testing.T) {
	var dialedServices []*fakePasteboardService
	controller := &IOSPasteboardController{
		dial: func(ios.DeviceEntry) (pasteboardService, error) {
			service := &fakePasteboardService{}
			dialedServices = append(dialedServices, service)
			return service, nil
		},
	}

	if err := controller.SetText("first"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if text, hasText, err := controller.GetText(); err != nil || !hasText || text != "first" {
		t.Fatalf("GetText = (%q, %v, %v), want (\"first\", true, nil)", text, hasText, err)
	}
	if len(dialedServices) != 1 {
		t.Fatalf("dialed %d times, want the connection to be reused", len(dialedServices))
	}

	dialedServices[0].failing = true
	if err := controller.SetText("second"); err == nil {
		t.Fatal("expected the failing service error")
	}
	if !dialedServices[0].closed {
		t.Fatal("the failed connection was not closed")
	}

	if err := controller.SetText("third"); err != nil {
		t.Fatalf("unexpected error after reconnect: %v", err)
	}
	if len(dialedServices) != 2 {
		t.Fatalf("dialed %d times, want a fresh connection after the error", len(dialedServices))
	}
}
