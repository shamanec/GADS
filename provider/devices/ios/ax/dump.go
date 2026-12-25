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
	"strconv"
)

// Request kinds found in the `associatedRequestType` of each tree dump entry. A dump is
// a flat list of the answers the device's accessibility translator collected from each
// element, and the kind says which question an entry answers.
const (
	requestSingleAttribute = 3 // one attribute of one element
	requestApplication     = 4 // the application element itself
	requestAttributeBatch  = 5 // a batch of attributes of one element, keyed by number
)

const (
	treeDumpTypeInitial    = "AXPTreeDumpTypeInitialDump"
	treeDumpTypeAdditional = "AXPTreeDumpTypeAdditionalData"
)

// objectKey is how the device names an element: the process it lives in and an object
// id inside that process. It stays the same for as long as the element exists.
type objectKey struct {
	pid      int64
	objectID uint64
}

func objectKeyOf(value any) (objectKey, bool) {
	translationObject, ok := value.(archivedObject)
	if !ok || translationObject.class != "AXPTranslationObject" {
		return objectKey{}, false
	}
	pid, hasPID := asInt64(translationObject.fields["pid"])
	objectID, hasObjectID := asUint64(translationObject.fields["objectID"])
	if !hasPID || !hasObjectID {
		return objectKey{}, false
	}
	return objectKey{pid: pid, objectID: objectID}, true
}

// rawElement holds the numbered attributes the device sent for one element.
type rawElement struct {
	isApplication bool
	// Attributes that arrived in a batch.
	attributes map[int64]any
	// Attributes that arrived one by one. Kept apart because the same number does not
	// always carry the same kind of value there.
	singles map[int64]any
}

type dumpKind int

const (
	// dumpInitial is the quick first pass: labels, frames, roles, traits, children.
	dumpInitial dumpKind = iota
	// dumpAdditional is the slower second pass with identifiers and the rest.
	dumpAdditional
	dumpOther
)

// treeDump is one accessibility tree dump as the device sent it.
type treeDump struct {
	kind dumpKind
	// Application elements in the order the device listed them, front app first.
	applications []objectKey
	elements     map[objectKey]*rawElement
	// Elements in the order their first answer appeared.
	order []objectKey
}

// parsePayload decodes one `processDataFromRemoteDevice:` payload. The service uses
// the same call for tree dumps, notifications and answers to single requests, so the
// result is nil without an error when the payload is valid but not a tree dump.
func parsePayload(payloadBytes []byte) (*treeDump, error) {
	root, err := decodeArchiveLayers(payloadBytes)
	if err != nil {
		return nil, err
	}
	resultData := field(root, "resultData")
	if resultData == nil {
		// An action reply or an error response carries no result.
		if _, isResponse := root.(archivedObject); isResponse {
			return nil, nil
		}
		return nil, fmt.Errorf("payload is not a translator response")
	}
	entries, hasTreeDump := field(resultData, "treeDump").([]any)
	if !hasTreeDump {
		return nil, nil
	}

	dump := &treeDump{kind: dumpOther, elements: map[objectKey]*rawElement{}}
	switch treeDumpType, _ := field(resultData, "treeDumpType").(string); treeDumpType {
	case treeDumpTypeInitial:
		dump.kind = dumpInitial
	case treeDumpTypeAdditional:
		dump.kind = dumpAdditional
	}

	for _, entry := range entries {
		requestType, _ := asInt64(field(entry, "associatedRequestType"))
		entryData := field(entry, "resultData")
		// The element the entry is about. Application entries have none - their
		// result is the element.
		subjectKey, hasSubject := objectKeyOf(field(entry, "associatedTranslationObject"))

		switch requestType {
		case requestApplication:
			applicationKey, ok := objectKeyOf(entryData)
			if !ok {
				continue
			}
			application := dump.touch(applicationKey)
			if !application.isApplication {
				application.isApplication = true
				dump.applications = append(dump.applications, applicationKey)
			}
		case requestAttributeBatch:
			batch, isBatch := entryData.(map[string]any)
			if !hasSubject || !isBatch {
				continue
			}
			element := dump.touch(subjectKey)
			for attributeKey, attributeValue := range batch {
				attributeNumber, err := strconv.ParseInt(attributeKey, 10, 64)
				if err != nil {
					continue
				}
				element.attributes[attributeNumber] = attributeValue
			}
		case requestSingleAttribute:
			if !hasSubject {
				continue
			}
			attributeNumber, _ := asInt64(field(entry, "attribute"))
			dump.touch(subjectKey).singles[attributeNumber] = entryData
		}
	}
	return dump, nil
}

// touch returns the element for key, adding it to the dump when it is new.
func (d *treeDump) touch(key objectKey) *rawElement {
	element, known := d.elements[key]
	if !known {
		element = &rawElement{attributes: map[int64]any{}, singles: map[int64]any{}}
		d.elements[key] = element
		d.order = append(d.order, key)
	}
	return element
}

// isEmpty reports whether the dump describes nothing. The device sends such dumps
// while the screen is animating.
func (d *treeDump) isEmpty() bool {
	return len(d.elements) == 0 || len(d.applications) == 0
}

// sameElements reports whether other describes the same set of elements, which is how
// an additional pass is matched to the initial pass it completes.
func (d *treeDump) sameElements(other *treeDump) bool {
	if len(d.elements) != len(other.elements) {
		return false
	}
	for key := range d.elements {
		if _, known := other.elements[key]; !known {
			return false
		}
	}
	return true
}

// absorb copies the attributes this dump lacks from extra, the additional pass of the
// same screen. Elements that are not in this dump are ignored.
func (d *treeDump) absorb(extra *treeDump) {
	for key, extraElement := range extra.elements {
		element, known := d.elements[key]
		if !known {
			continue
		}
		for attributeNumber, attributeValue := range extraElement.attributes {
			if _, present := element.attributes[attributeNumber]; !present {
				element.attributes[attributeNumber] = attributeValue
			}
		}
		for attributeNumber, attributeValue := range extraElement.singles {
			if _, present := element.singles[attributeNumber]; !present {
				element.singles[attributeNumber] = attributeValue
			}
		}
	}
}
