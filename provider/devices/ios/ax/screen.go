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

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Rect is a frame in logical points, in screen coordinates.
type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Center returns the point in the middle of the frame, where a tap on the element lands.
func (r Rect) Center() (x, y float64) {
	return r.X + r.Width/2, r.Y + r.Height/2
}

func (r Rect) area() float64 {
	return math.Max(r.Width, 0) * math.Max(r.Height, 0)
}

func (r Rect) intersects(other Rect) bool {
	left := math.Max(r.X, other.X)
	top := math.Max(r.Y, other.Y)
	right := math.Min(r.X+r.Width, other.X+other.Width)
	bottom := math.Min(r.Y+r.Height, other.Y+other.Height)
	return right > left && bottom > top
}

// parseRect reads the `{{x, y}, {w, h}}` string the device sends for a frame.
func parseRect(rectString string) (Rect, bool) {
	numberStrings := strings.FieldsFunc(rectString, func(character rune) bool {
		return character == '{' || character == '}' || character == ',' || character == ' '
	})
	if len(numberStrings) != 4 {
		return Rect{}, false
	}
	var numbers [4]float64
	for numberIndex, numberString := range numberStrings {
		number, err := strconv.ParseFloat(numberString, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return Rect{}, false
		}
		// The device sends values like 33.000000000000043 - a tenth of a point is
		// more precision than any consumer needs.
		numbers[numberIndex] = math.Round(number*10) / 10
	}
	return Rect{X: numbers[0], Y: numbers[1], Width: numbers[2], Height: numbers[3]}, true
}

// App is an application that has elements on the screen.
type App struct {
	PID  int64  `json:"pid"`
	Name string `json:"name,omitempty"`
}

// Element is one accessibility element: something VoiceOver would stop on, or a
// container of such elements.
type Element struct {
	// ID is a short handle for the element. It is derived from the name the device
	// has for it, so it stays the same across reads for as long as the element lives.
	ID   string `json:"id"`
	Role string `json:"role"`
	// Label is the text VoiceOver would speak for the element.
	Label string `json:"label,omitempty"`
	// Value is the current value: the text of a field, "1"/"0" of a switch. It is a
	// pointer because an empty value (an empty text field) differs from no value.
	Value *string `json:"value,omitempty"`
	// Identifier is the accessibilityIdentifier assigned by the app developer. It is
	// only known when the read was not a fast one.
	Identifier string   `json:"identifier,omitempty"`
	Hint       string   `json:"hint,omitempty"`
	Frame      *Rect    `json:"frame,omitempty"`
	Traits     []string `json:"traits"`
	Enabled    bool     `json:"enabled"`
	Selected   bool     `json:"selected"`
	// Focused is true for the text element that currently has the keyboard.
	Focused bool `json:"focused"`
	// ParentID is the ID of the parent element, empty for an application.
	ParentID string `json:"parent_id,omitempty"`
	Depth    int    `json:"depth"`
	// PID is the process the element lives in. For the content of a web view that is
	// the web content process, not the app.
	PID int64 `json:"pid"`
	// AppPID is the process of the application the element was reached from.
	AppPID int64 `json:"app_pid,omitempty"`
	// OnScreen is false when the frame of the element lies outside the screen.
	OnScreen bool `json:"on_screen"`
	// Raw holds every numbered attribute the device sent, when the read asked for it.
	Raw map[string]any `json:"raw,omitempty"`

	// key is the name the device has for the element, needed to ask it about a single
	// attribute or to perform an accessibility action on it.
	key objectKey
}

// Screen is one reading of what is on the device screen.
type Screen struct {
	// Width and Height are the logical screen size in points.
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
	// Apps lists the applications with elements on the screen, front app first.
	Apps []App `json:"apps"`
	// Elements lists the elements depth-first in the order the device has them. The
	// tree is expressed through ParentID and Depth.
	Elements []Element `json:"elements"`
	// Complete is true when the additional pass of the device, which carries the
	// identifiers and hints, is part of the reading.
	Complete bool `json:"complete"`
}

// ElementByID returns the element with the given ID.
func (s *Screen) ElementByID(elementID string) (*Element, bool) {
	for elementIndex := range s.Elements {
		if s.Elements[elementIndex].ID == elementID {
			return &s.Elements[elementIndex], true
		}
	}
	return nil, false
}

type buildOptions struct {
	// includeOffscreen keeps the elements outside the screen and walks hidden children.
	includeOffscreen bool
	// raw attaches every numbered attribute to each element.
	raw bool
}

// elementID folds the object id and the pid of an element into 8 hex characters.
// That is unique enough within one screen and buildScreen settles the rare collision.
func elementID(key objectKey) string {
	hash := key.objectID ^ (key.objectID >> 32) ^ (uint64(key.pid) << 17)
	hash *= 0x9E3779B97F4A7C15
	return fmt.Sprintf("%08x", uint32(hash>>32))
}

// valueText returns a readable value, including an empty or whitespace-only string.
// A missing attribute or an unsupported value is not evidence of an empty field.
func valueText(value any) (string, bool) {
	switch typedValue := value.(type) {
	case int64:
		return strconv.FormatInt(typedValue, 10), true
	case uint64:
		return strconv.FormatUint(typedValue, 10), true
	case float64:
		return strconv.FormatFloat(typedValue, 'f', -1, 64), true
	}
	return plainText(value)
}

// trimmedText returns the text of value without surrounding whitespace, empty when
// there is none.
func trimmedText(value any) string {
	text, _ := valueText(value)
	return strings.TrimSpace(text)
}

func frameOf(element *rawElement) (Rect, bool) {
	rectString, ok := field(element.attributes[attributeFrame], "NS.rectval").(string)
	if !ok {
		return Rect{}, false
	}
	return parseRect(rectString)
}

// childrenOf returns the children of an element. The device keeps two lists - the
// visible ones are preferred unless the off-screen elements were asked for, and each
// list is the fallback of the other because not every element has both.
func childrenOf(element *rawElement, includeOffscreen bool) []objectKey {
	childKeys := func(attributeNumber int64) []objectKey {
		children, _ := element.attributes[attributeNumber].([]any)
		keys := make([]objectKey, 0, len(children))
		for _, child := range children {
			if childKey, ok := objectKeyOf(child); ok {
				keys = append(keys, childKey)
			}
		}
		return keys
	}
	preferred, fallback := int64(attributeVisibleChildren), int64(attributeChildren)
	if includeOffscreen {
		preferred, fallback = fallback, preferred
	}
	if keys := childKeys(preferred); len(keys) > 0 {
		return keys
	}
	return childKeys(fallback)
}

// pendingElement is an element waiting to be visited while the tree is walked.
type pendingElement struct {
	key      objectKey
	parentID string
	depth    int
	appPID   int64
}

// buildScreen turns a raw dump into the element list of a Screen.
func buildScreen(dump *treeDump, options buildOptions) *Screen {
	screen := &Screen{Apps: []App{}, Elements: []Element{}}

	// The screen is as large as the largest application frame.
	for _, applicationKey := range dump.applications {
		if frame, ok := frameOf(dump.elements[applicationKey]); ok {
			screen.Width = math.Max(screen.Width, frame.X+frame.Width)
			screen.Height = math.Max(screen.Height, frame.Y+frame.Height)
		}
	}
	screenBounds := Rect{Width: screen.Width, Height: screen.Height}

	visited := map[objectKey]bool{}
	usedIDs := map[string]bool{}

	// Depth-first from each application in the child order of the device. The stack
	// is filled in reverse so the first application and the first child pop first.
	stack := make([]pendingElement, 0, len(dump.order))
	for applicationIndex := len(dump.applications) - 1; applicationIndex >= 0; applicationIndex-- {
		applicationKey := dump.applications[applicationIndex]
		stack = append(stack, pendingElement{key: applicationKey, appPID: applicationKey.pid})
	}
	orphansQueued := false

	for {
		if len(stack) == 0 {
			// Elements the device described but no application reaches (rare) are
			// walked last, as roots one level below the applications.
			if orphansQueued {
				break
			}
			orphansQueued = true
			for orderIndex := len(dump.order) - 1; orderIndex >= 0; orderIndex-- {
				if orphanKey := dump.order[orderIndex]; !visited[orphanKey] {
					stack = append(stack, pendingElement{key: orphanKey, depth: 1})
				}
			}
			continue
		}
		pending := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		if visited[pending.key] {
			continue
		}
		visited[pending.key] = true
		described, isDescribed := dump.elements[pending.key]
		if !isDescribed {
			continue
		}

		id := elementID(pending.key)
		for usedIDs[id] {
			id += "x"
		}
		usedIDs[id] = true

		frame, hasFrame := frameOf(described)
		var onScreen bool
		switch {
		case !hasFrame:
			onScreen = described.isApplication
		case screenBounds.area() > 0:
			onScreen = frame.intersects(screenBounds)
		default:
			// The screen size is unknown, any element with a size counts.
			onScreen = frame.area() > 0
		}
		included := onScreen || options.includeOffscreen || described.isApplication

		// The children are walked even when the element itself is left out, so an
		// off-screen or frameless container does not hide what is in it. They then
		// hang under the nearest ancestor that is in the output, which keeps every
		// ParentID pointing at an element the consumer can find.
		childParentID, childDepth := pending.parentID, pending.depth
		if included {
			childParentID, childDepth = id, pending.depth+1
		}
		children := childrenOf(described, options.includeOffscreen)
		for childIndex := len(children) - 1; childIndex >= 0; childIndex-- {
			stack = append(stack, pendingElement{
				key:      children[childIndex],
				parentID: childParentID,
				depth:    childDepth,
				appPID:   pending.appPID,
			})
		}

		label := trimmedText(described.attributes[attributeLabel])
		if label == "" {
			label = trimmedText(described.attributes[attributeLabelPlain])
		}
		if described.isApplication {
			screen.Apps = append(screen.Apps, App{PID: pending.key.pid, Name: label})
		}
		if !included {
			continue
		}

		traitBits, _ := asUint64(described.attributes[attributeTraits])
		roleNumber, hasRoleNumber := asInt64(described.attributes[attributeRole])

		element := Element{
			ID:         id,
			Label:      label,
			Identifier: trimmedText(described.attributes[attributeIdentifier]),
			Hint:       trimmedText(described.attributes[attributeHint]),
			Traits:     traitNames(traitBits),
			Enabled:    traitBits&traitNotEnabled == 0,
			Selected:   traitBits&traitSelected != 0,
			Focused:    traitBits&traitIsEditing != 0,
			ParentID:   pending.parentID,
			Depth:      pending.depth,
			PID:        pending.key.pid,
			AppPID:     pending.appPID,
			OnScreen:   onScreen,
			key:        pending.key,
		}
		if hasFrame {
			element.Frame = &frame
		}
		hasText := label != ""
		if value, hasValue := valueText(described.attributes[attributeValue]); hasValue {
			element.Value = &value
			hasText = hasText || strings.TrimSpace(value) != ""
		}
		element.Role = roleName(roleNumber, hasRoleNumber, traitBits, described.isApplication, hasText)
		if options.raw {
			element.Raw = rawAttributes(described)
		}
		screen.Elements = append(screen.Elements, element)
	}
	return screen
}

// rawAttributes returns every numbered attribute of an element in a JSON friendly form.
// The attributes that arrived one by one are prefixed, as their numbers can carry a
// different kind of value than the same number in a batch.
func rawAttributes(element *rawElement) map[string]any {
	raw := make(map[string]any, len(element.attributes)+len(element.singles))
	for attributeNumber, attributeValue := range element.attributes {
		raw[strconv.FormatInt(attributeNumber, 10)] = jsonValue(attributeValue)
	}
	for attributeNumber, attributeValue := range element.singles {
		raw["single_"+strconv.FormatInt(attributeNumber, 10)] = jsonValue(attributeValue)
	}
	return raw
}
