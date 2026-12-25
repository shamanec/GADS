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
	"testing"

	"howett.net/plist"
)

// archiveBuilder writes NSKeyedArchiver plists for the tests, with the same object
// layout the device uses: a flat table of objects pointing at each other with UIDs.
type archiveBuilder struct {
	t       *testing.T
	objects []any
	classes map[string]plist.UID
}

func newArchiveBuilder(t *testing.T) *archiveBuilder {
	return &archiveBuilder{t: t, objects: []any{"$null"}, classes: map[string]plist.UID{}}
}

// add stores a value in the object table and returns the UID that points at it.
func (b *archiveBuilder) add(value any) plist.UID {
	b.objects = append(b.objects, value)
	return plist.UID(len(b.objects) - 1)
}

func (b *archiveBuilder) class(className string) plist.UID {
	if classUID, known := b.classes[className]; known {
		return classUID
	}
	classUID := b.add(map[string]any{"$classname": className, "$classes": []any{className, "NSObject"}})
	b.classes[className] = classUID
	return classUID
}

func (b *archiveBuilder) object(className string, fields map[string]any) plist.UID {
	instance := map[string]any{"$class": b.class(className)}
	for fieldName, fieldValue := range fields {
		instance[fieldName] = fieldValue
	}
	return b.add(instance)
}

func (b *archiveBuilder) array(items ...plist.UID) plist.UID {
	references := make([]any, len(items))
	for itemIndex, item := range items {
		references[itemIndex] = item
	}
	return b.object("NSArray", map[string]any{"NS.objects": references})
}

func (b *archiveBuilder) dictionary(keys []any, values []plist.UID) plist.UID {
	keyReferences := make([]any, len(keys))
	for keyIndex, key := range keys {
		keyReferences[keyIndex] = b.add(key)
	}
	valueReferences := make([]any, len(values))
	for valueIndex, value := range values {
		valueReferences[valueIndex] = value
	}
	return b.object("NSDictionary", map[string]any{"NS.keys": keyReferences, "NS.objects": valueReferences})
}

func (b *archiveBuilder) bytes(root plist.UID) []byte {
	b.t.Helper()
	archiveBytes, err := plist.Marshal(map[string]any{
		"$version":  100000,
		"$archiver": "NSKeyedArchiver",
		"$top":      map[string]any{"root": root},
		"$objects":  b.objects,
	}, plist.BinaryFormat)
	if err != nil {
		b.t.Fatalf("failed to build the test archive - %s", err)
	}
	return archiveBytes
}

// wrapInData archives inner as an NSMutableData, the outer layer of every payload.
func wrapInData(t *testing.T, inner []byte) []byte {
	builder := newArchiveBuilder(t)
	return builder.bytes(builder.object("NSMutableData", map[string]any{"NS.data": inner}))
}

// testElement describes one element of a tree dump built for a test.
type testElement struct {
	key         objectKey
	application bool
	label       string
	frame       string
	identifier  string
	value       *string
	traits      uint64
	children    []objectKey
	// hiddenChildren are only in the list of all children, not in the visible ones.
	hiddenChildren []objectKey
}

func (b *archiveBuilder) translationObject(key objectKey) plist.UID {
	return b.object("AXPTranslationObject", map[string]any{"pid": key.pid, "objectID": b.add(key.objectID)})
}

// treeDumpPayload builds the payload of a tree dump the way the device sends it: one
// application entry per application element and one attribute batch per element.
func treeDumpPayload(t *testing.T, treeDumpType string, elements []testElement) []byte {
	builder := newArchiveBuilder(t)
	entries := []plist.UID{}

	for _, element := range elements {
		if element.application {
			entries = append(entries, builder.object("AXPTranslatorResponse", map[string]any{
				"associatedRequestType": requestApplication,
				"resultData":            builder.translationObject(element.key),
			}))
		}

		attributeNumbers := []any{}
		attributeValues := []plist.UID{}
		addAttribute := func(attributeNumber int, value plist.UID) {
			attributeNumbers = append(attributeNumbers, attributeNumber)
			attributeValues = append(attributeValues, value)
		}
		if element.label != "" {
			addAttribute(attributeLabel, builder.add(element.label))
		}
		if element.frame != "" {
			addAttribute(attributeFrame, builder.object("NSValue", map[string]any{"NS.rectval": builder.add(element.frame)}))
		}
		if element.identifier != "" {
			addAttribute(attributeIdentifier, builder.add(element.identifier))
		}
		if element.value != nil {
			addAttribute(attributeValue, builder.add(*element.value))
		}
		if element.traits != 0 {
			addAttribute(attributeTraits, builder.add(element.traits))
		}
		childReferences := func(childKeys []objectKey) plist.UID {
			references := make([]plist.UID, len(childKeys))
			for childIndex, childKey := range childKeys {
				references[childIndex] = builder.translationObject(childKey)
			}
			return builder.array(references...)
		}
		if len(element.children) > 0 {
			addAttribute(attributeVisibleChildren, childReferences(element.children))
		}
		if len(element.children)+len(element.hiddenChildren) > 0 {
			addAttribute(attributeChildren, childReferences(append(append([]objectKey{}, element.children...), element.hiddenChildren...)))
		}

		entries = append(entries, builder.object("AXPTranslatorResponse", map[string]any{
			"associatedRequestType":       requestAttributeBatch,
			"associatedTranslationObject": builder.translationObject(element.key),
			"resultData":                  builder.dictionary(attributeNumbers, attributeValues),
		}))
	}

	resultData := builder.dictionary(
		[]any{"treeDumpType", "treeDump"},
		[]plist.UID{builder.add(treeDumpType), builder.array(entries...)},
	)
	root := builder.object("AXPTranslatorResponse", map[string]any{"resultData": resultData})
	return wrapInData(t, builder.bytes(root))
}

func stringPointer(value string) *string {
	return &value
}

// Keys of the elements of the screen most tests read: a Settings-like app with a
// header, a switch row, an off-screen row and a container that is itself off screen
// but holds a visible button.
var (
	appKey       = objectKey{pid: 100, objectID: 1}
	headerKey    = objectKey{pid: 100, objectID: 2}
	switchKey    = objectKey{pid: 100, objectID: 3}
	offscreenKey = objectKey{pid: 100, objectID: 4}
	containerKey = objectKey{pid: 100, objectID: 5}
	buttonKey    = objectKey{pid: 100, objectID: 6}
	// An object id above the signed 64 bit range, as devices do send.
	webTextKey = objectKey{pid: 200, objectID: 18446744073709551614}
)

func settingsElements(withIdentifiers bool) []testElement {
	elements := []testElement{
		{key: appKey, application: true, label: "Settings", frame: "{{0, 0}, {375, 667}}",
			children: []objectKey{headerKey, switchKey, containerKey}, hiddenChildren: []objectKey{offscreenKey}},
		{key: headerKey, label: "Settings", frame: "{{16, 77.5}, {133, 41}}", traits: traitHeader | traitStaticText},
		{key: switchKey, label: "Airplane Mode", frame: "{{16, 438}, {343, 52}}", value: stringPointer("0"),
			traits: traitButton | traitStaticText | traitToggle},
		{key: offscreenKey, label: "General", frame: "{{16, 900}, {343, 52}}", traits: traitButton},
		{key: containerKey, frame: "{{0, 700}, {375, 100}}", children: []objectKey{buttonKey, webTextKey}},
		{key: buttonKey, label: "Search", frame: "{{33.000000000000043, 596}, {309, 38}}", traits: traitButton | traitNotEnabled},
		{key: webTextKey, label: "Web text", frame: "{{10, 10}, {50, 20}}"},
	}
	if withIdentifiers {
		elements[2].identifier = "com.apple.settings.airplaneMode"
	}
	return elements
}
