/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package ax

import (
	"encoding/json"
	"reflect"
	"testing"

	"howett.net/plist"
)

func parseTestDump(t *testing.T, treeDumpType string, elements []testElement) *treeDump {
	t.Helper()
	dump, err := parsePayload(treeDumpPayload(t, treeDumpType, elements))
	if err != nil {
		t.Fatalf("failed to parse the payload - %s", err)
	}
	if dump == nil {
		t.Fatal("the payload was not recognized as a tree dump")
	}
	return dump
}

func elementLabels(screen *Screen) []string {
	labels := make([]string, len(screen.Elements))
	for elementIndex, element := range screen.Elements {
		labels[elementIndex] = element.Label
	}
	return labels
}

func elementByLabel(t *testing.T, screen *Screen, label string) Element {
	t.Helper()
	for _, element := range screen.Elements {
		if element.Label == label && element.Role != RoleApplication {
			return element
		}
	}
	t.Fatalf("no element labelled %q in %v", label, elementLabels(screen))
	return Element{}
}

func TestParsePayloadReadsTreeDump(t *testing.T) {
	dump := parseTestDump(t, treeDumpTypeInitial, settingsElements(false))

	if dump.kind != dumpInitial {
		t.Errorf("kind = %d, want initial", dump.kind)
	}
	if !reflect.DeepEqual(dump.applications, []objectKey{appKey}) {
		t.Errorf("applications = %v", dump.applications)
	}
	if len(dump.elements) != 7 {
		t.Errorf("got %d elements, want 7", len(dump.elements))
	}
	// An object id above the signed range must survive, it names the element.
	if _, known := dump.elements[webTextKey]; !known {
		t.Errorf("element with a large object id is missing")
	}
	if dump.isEmpty() {
		t.Errorf("dump with elements reported as empty")
	}
}

func TestParsePayloadIgnoresResponsesWithoutTreeDump(t *testing.T) {
	// The answer to a single attribute request: a translator response whose result
	// is a plain value.
	builder := newArchiveBuilder(t)
	root := builder.object("AXPTranslatorResponse", map[string]any{
		"attribute":  attributeLabel,
		"resultData": builder.add("Settings"),
	})
	dump, err := parsePayload(wrapInData(t, builder.bytes(root)))
	if err != nil || dump != nil {
		t.Errorf("dump = %v, err = %v, want nil and no error", dump, err)
	}

	if _, err := parsePayload([]byte("not an archive")); err == nil {
		t.Errorf("garbage was accepted as a payload")
	}
}

func TestDecodeArchiveCutsReferenceCycles(t *testing.T) {
	builder := newArchiveBuilder(t)
	// The object will be stored at index 2 (after $null and its class), and points
	// at itself.
	builder.class("AXPTranslationObject")
	root := builder.object("AXPTranslationObject", map[string]any{"parent": plist.UID(2)})

	decoded, err := decodeArchive(builder.bytes(root))
	if err != nil {
		t.Fatalf("failed to decode - %s", err)
	}
	if parent := field(decoded, "parent"); parent != nil {
		t.Errorf("the cycle was not cut, parent = %v", parent)
	}
}

func TestBuildScreenWalksTheTree(t *testing.T) {
	screen := buildScreen(parseTestDump(t, treeDumpTypeInitial, settingsElements(true)), buildOptions{})

	if screen.Width != 375 || screen.Height != 667 {
		t.Errorf("screen size = %vx%v, want 375x667", screen.Width, screen.Height)
	}
	if !reflect.DeepEqual(screen.Apps, []App{{PID: 100, Name: "Settings"}}) {
		t.Errorf("apps = %v", screen.Apps)
	}
	// Depth-first in the child order of the device. The off-screen row and the
	// off-screen container are left out, what the container holds is kept.
	wantLabels := []string{"Settings", "Settings", "Airplane Mode", "Search", "Web text"}
	if !reflect.DeepEqual(elementLabels(screen), wantLabels) {
		t.Fatalf("labels = %v, want %v", elementLabels(screen), wantLabels)
	}

	application := screen.Elements[0]
	if application.Role != RoleApplication || application.Depth != 0 || application.ParentID != "" {
		t.Errorf("application = %+v", application)
	}

	airplaneMode := elementByLabel(t, screen, "Airplane Mode")
	if airplaneMode.Role != RoleSwitch {
		t.Errorf("role = %q, want switch", airplaneMode.Role)
	}
	if airplaneMode.Value == nil || *airplaneMode.Value != "0" {
		t.Errorf("value = %v, want 0", airplaneMode.Value)
	}
	if airplaneMode.Identifier != "com.apple.settings.airplaneMode" {
		t.Errorf("identifier = %q", airplaneMode.Identifier)
	}
	if airplaneMode.ParentID != application.ID || airplaneMode.Depth != 1 {
		t.Errorf("parent = %q depth = %d, want %q and 1", airplaneMode.ParentID, airplaneMode.Depth, application.ID)
	}
	if !reflect.DeepEqual(airplaneMode.Traits, []string{"button", "static_text", "toggle"}) {
		t.Errorf("traits = %v", airplaneMode.Traits)
	}
	if !airplaneMode.Enabled || !airplaneMode.OnScreen {
		t.Errorf("enabled = %v on_screen = %v, want both true", airplaneMode.Enabled, airplaneMode.OnScreen)
	}

	header := elementByLabel(t, screen, "Settings")
	if header.Role != RoleHeader || header.Value != nil {
		t.Errorf("header role = %q value = %v", header.Role, header.Value)
	}

	// The button sits in a container that is left out, so it hangs under the
	// application: every parent id must point at an element of the output.
	search := elementByLabel(t, screen, "Search")
	if search.ParentID != application.ID || search.Depth != 1 {
		t.Errorf("search parent = %q depth = %d, want the application and 1", search.ParentID, search.Depth)
	}
	if search.Enabled {
		t.Errorf("an element with the not_enabled trait is reported as enabled")
	}
	wantFrame := Rect{X: 33, Y: 596, Width: 309, Height: 38}
	if search.Frame == nil || *search.Frame != wantFrame {
		t.Errorf("frame = %v, want %v", search.Frame, wantFrame)
	}
	if centerX, centerY := search.Frame.Center(); centerX != 187.5 || centerY != 615 {
		t.Errorf("center = %v,%v", centerX, centerY)
	}

	// The content of a web view lives in another process but belongs to the app.
	webText := elementByLabel(t, screen, "Web text")
	if webText.PID != 200 || webText.AppPID != 100 || webText.Role != RoleText {
		t.Errorf("web text = %+v", webText)
	}

	for _, element := range screen.Elements {
		if element.ParentID == "" {
			continue
		}
		if _, found := screen.ElementByID(element.ParentID); !found {
			t.Errorf("element %q has a parent id that is not in the output", element.Label)
		}
	}
}

func TestBuildScreenIncludesOffscreenElementsOnRequest(t *testing.T) {
	screen := buildScreen(parseTestDump(t, treeDumpTypeInitial, settingsElements(false)), buildOptions{includeOffscreen: true})

	general := elementByLabel(t, screen, "General")
	if general.OnScreen {
		t.Errorf("an element below the screen is reported as on screen")
	}
	// The container is now part of the output and the button hangs under it.
	search := elementByLabel(t, screen, "Search")
	container, found := screen.ElementByID(search.ParentID)
	if !found || container.Role != RoleOther || search.Depth != 2 {
		t.Errorf("search parent = %+v depth = %d", container, search.Depth)
	}
}

func TestElementIDsAreStableAcrossReads(t *testing.T) {
	firstRead := buildScreen(parseTestDump(t, treeDumpTypeInitial, settingsElements(false)), buildOptions{})
	secondRead := buildScreen(parseTestDump(t, treeDumpTypeInitial, settingsElements(true)), buildOptions{})

	seenIDs := map[string]bool{}
	for elementIndex, element := range firstRead.Elements {
		if seenIDs[element.ID] {
			t.Errorf("id %q is used twice", element.ID)
		}
		seenIDs[element.ID] = true
		if secondRead.Elements[elementIndex].ID != element.ID {
			t.Errorf("id of %q changed between reads", element.Label)
		}
	}
}

func TestRawAttributesAreJSONEncodable(t *testing.T) {
	screen := buildScreen(parseTestDump(t, treeDumpTypeInitial, settingsElements(true)), buildOptions{raw: true})

	airplaneMode := elementByLabel(t, screen, "Airplane Mode")
	if airplaneMode.Raw["25"] != "com.apple.settings.airplaneMode" {
		t.Errorf("raw identifier = %v", airplaneMode.Raw["25"])
	}
	if _, err := json.Marshal(screen); err != nil {
		t.Errorf("the screen cannot be written as JSON - %s", err)
	}
}

func TestParseRect(t *testing.T) {
	rect, ok := parseRect("{{16, 77.5}, {133, 41}}")
	if !ok || rect != (Rect{X: 16, Y: 77.5, Width: 133, Height: 41}) {
		t.Errorf("rect = %v ok = %v", rect, ok)
	}
	for _, invalid := range []string{"", "{{1, 2}, {3}}", "{{a, 2}, {3, 4}}", "{{inf, 2}, {3, 4}}"} {
		if _, ok := parseRect(invalid); ok {
			t.Errorf("%q was accepted as a rect", invalid)
		}
	}
}

func TestRoleNameFollowsTraits(t *testing.T) {
	testCases := []struct {
		name          string
		roleNumber    int64
		hasRoleNumber bool
		traitBits     uint64
		isApplication bool
		hasText       bool
		want          string
	}{
		{name: "application element", isApplication: true, want: RoleApplication},
		// Trait values below were read from Settings on a device.
		{name: "switch row", roleNumber: 3, hasRoleNumber: true, traitBits: 9007207844675649, hasText: true, want: RoleSwitch},
		{name: "search field", roleNumber: 15, hasRoleNumber: true, traitBits: 146029151232, want: RoleSearchField},
		{name: "button", roleNumber: 2, hasRoleNumber: true, traitBits: 8589934657, hasText: true, want: RoleButton},
		{name: "header", roleNumber: 6, hasRoleNumber: true, traitBits: 8590000192, hasText: true, want: RoleHeader},
		{name: "plain text", roleNumber: 14, hasRoleNumber: true, traitBits: 146028888064, hasText: true, want: RoleText},
		{name: "role number without traits", roleNumber: 2, hasRoleNumber: true, want: RoleButton},
		{name: "container", want: RoleOther},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			got := roleName(testCase.roleNumber, testCase.hasRoleNumber, testCase.traitBits, testCase.isApplication, testCase.hasText)
			if got != testCase.want {
				t.Errorf("role = %q, want %q", got, testCase.want)
			}
		})
	}
}
