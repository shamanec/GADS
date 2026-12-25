/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 *
 * The accessibility tree protocol and its parsing are ported from iphone-cli
 * (https://github.com/HyunSeob/iphone-cli), Copyright (c) 2026 HyunSeob, MIT License.
 */

package ax

// The device numbers its accessibility attributes instead of naming them. These are
// the numbers this package understands, mapped by iphone-cli on iOS 27 and confirmed
// to be the same on iOS 26.5. Numbers not listed here are only available through the
// raw output of a read.
const (
	// attributeLabel is the text VoiceOver would speak. String or attributed string.
	attributeLabel = 3
	// attributeChildren lists every child element, on screen or not.
	attributeChildren = 8
	// attributeVisibleChildren lists the children the device considers visible.
	attributeVisibleChildren = 9
	// attributeFrame is `{{x, y}, {w, h}}` in logical points, in screen coordinates.
	attributeFrame = 21
	// attributeHint is the text VoiceOver adds after the label.
	attributeHint = 23
	// attributeIdentifier is the accessibilityIdentifier the app developer assigned.
	// It only arrives in the additional pass.
	attributeIdentifier = 25
	// attributeLabelPlain is the label as plain text, when attributeLabel is attributed.
	attributeLabelPlain = 33
	// attributeRole is a role number, see roleName.
	attributeRole = 45
	// attributeValue is the current value: the text of a field, "1"/"0" of a switch,
	// the percentage of a slider.
	attributeValue = 53
	// attributeTraits is a bit set of UIAccessibilityTraits, see the trait constants.
	attributeTraits = 77
)

// Role numbers that say something the traits do not.
const (
	roleApplication = 1
	roleButton      = 2
	roleSwitch      = 3
)

// UIAccessibilityTraits bits: the public ones plus the private ones seen on devices.
const (
	traitButton            uint64 = 1 << 0
	traitLink              uint64 = 1 << 1
	traitImage             uint64 = 1 << 2
	traitSelected          uint64 = 1 << 3
	traitPlaysSound        uint64 = 1 << 4
	traitKeyboardKey       uint64 = 1 << 5
	traitStaticText        uint64 = 1 << 6
	traitSummary           uint64 = 1 << 7
	traitNotEnabled        uint64 = 1 << 8
	traitUpdatesFrequently uint64 = 1 << 9
	traitSearchField       uint64 = 1 << 10
	traitStartsMedia       uint64 = 1 << 11
	traitAdjustable        uint64 = 1 << 12
	traitDirectInteraction uint64 = 1 << 13
	traitCausesPageTurn    uint64 = 1 << 14
	traitTabBar            uint64 = 1 << 15
	traitHeader            uint64 = 1 << 16
	traitTextEntry         uint64 = 1 << 18 // editable text: a text field or a text view
	traitIsEditing         uint64 = 1 << 21 // the text element that currently has the keyboard
	traitSecureText        uint64 = 1 << 24
	traitBackButton        uint64 = 1 << 27
	traitTabButton         uint64 = 1 << 28
	traitToggle            uint64 = 1 << 53
)

// namedTraits lists the trait bits in the order their names are reported.
var namedTraits = []struct {
	bit  uint64
	name string
}{
	{traitButton, "button"},
	{traitLink, "link"},
	{traitImage, "image"},
	{traitSelected, "selected"},
	{traitPlaysSound, "plays_sound"},
	{traitKeyboardKey, "keyboard_key"},
	{traitStaticText, "static_text"},
	{traitSummary, "summary"},
	{traitNotEnabled, "not_enabled"},
	{traitUpdatesFrequently, "updates_frequently"},
	{traitSearchField, "search_field"},
	{traitStartsMedia, "starts_media"},
	{traitAdjustable, "adjustable"},
	{traitDirectInteraction, "direct_interaction"},
	{traitCausesPageTurn, "causes_page_turn"},
	{traitTabBar, "tab_bar"},
	{traitHeader, "header"},
	{traitTextEntry, "text_entry"},
	{traitIsEditing, "editing"},
	{traitSecureText, "secure_text"},
	{traitBackButton, "back_button"},
	{traitTabButton, "tab_button"},
	{traitToggle, "toggle"},
}

// traitNames returns the names of the known traits set in traitBits. Unknown bits are
// left out.
func traitNames(traitBits uint64) []string {
	names := []string{}
	for _, namedTrait := range namedTraits {
		if traitBits&namedTrait.bit != 0 {
			names = append(names, namedTrait.name)
		}
	}
	return names
}

// Role names an element can have. They are part of the output contract.
const (
	RoleApplication     = "application"
	RoleSecureTextField = "secure_text_field"
	RoleSearchField     = "search_field"
	RoleTextField       = "text_field"
	RoleSwitch          = "switch"
	RoleKey             = "key"
	RoleTab             = "tab"
	RoleAdjustable      = "adjustable"
	RoleLink            = "link"
	RoleButton          = "button"
	RoleHeader          = "header"
	RoleImage           = "image"
	RoleText            = "text"
	RoleTabBar          = "tab_bar"
	RoleOther           = "other"
)

// roleName picks the role of an element. The trait bits are the dependable source,
// being a public and stable set - the role number refines what traits cannot say.
// The order matters: an element usually has several traits and the most specific wins.
func roleName(roleNumber int64, hasRoleNumber bool, traitBits uint64, isApplication bool, hasText bool) string {
	hasRole := func(wantedRole int64) bool { return hasRoleNumber && roleNumber == wantedRole }
	switch {
	case isApplication || hasRole(roleApplication):
		return RoleApplication
	case traitBits&traitSecureText != 0:
		return RoleSecureTextField
	case traitBits&traitSearchField != 0:
		return RoleSearchField
	case traitBits&traitTextEntry != 0:
		return RoleTextField
	case traitBits&traitToggle != 0 || hasRole(roleSwitch):
		return RoleSwitch
	case traitBits&traitKeyboardKey != 0:
		return RoleKey
	case traitBits&traitTabButton != 0:
		return RoleTab
	case traitBits&traitAdjustable != 0:
		return RoleAdjustable
	case traitBits&traitLink != 0:
		return RoleLink
	case traitBits&traitButton != 0 || hasRole(roleButton):
		return RoleButton
	case traitBits&traitHeader != 0:
		return RoleHeader
	case traitBits&traitImage != 0:
		return RoleImage
	case traitBits&traitStaticText != 0:
		return RoleText
	case traitBits&traitTabBar != 0:
		return RoleTabBar
	case hasText:
		// No telling trait: a row of plain text.
		return RoleText
	}
	return RoleOther
}
