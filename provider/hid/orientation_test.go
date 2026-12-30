package hid

import (
	"testing"
)

func TestSetDeviceOrientationSendsTheChangeAndReadsTheReply(t *testing.T) {
	conn := &fakeConn{replies: []map[string]interface{}{{
		"currentDeviceOrientation":        "landscapeLeft",
		"currentDeviceNonFlatOrientation": "landscapeLeft",
	}}}

	reportedOrientation, err := setDeviceOrientation(conn, DeviceOrientationLandscapeLeft)
	if err != nil {
		t.Fatalf("setDeviceOrientation: %v", err)
	}
	if reportedOrientation != DeviceOrientationLandscapeLeft {
		t.Fatalf("reported orientation = %q, want %q", reportedOrientation, DeviceOrientationLandscapeLeft)
	}

	if len(conn.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(conn.sent))
	}
	request := conn.sent[0]
	if request["featureIdentifier"] != orientationFeatureIdentifier || request["messageType"] != orientationMessageType {
		t.Fatalf("unexpected request envelope %v", request)
	}
	payload, _ := request["payload"].(map[string]interface{})
	change, _ := payload["changeOrientation"].(map[string]interface{})
	if change["_0"] != "landscapeLeft" {
		t.Fatalf("changeOrientation = %v, want landscapeLeft", change)
	}
}

func TestSetDeviceOrientationRejectsAnUnexpectedReply(t *testing.T) {
	conn := &fakeConn{replies: []map[string]interface{}{{"error": "nope"}}}
	if _, err := setDeviceOrientation(conn, DeviceOrientationPortrait); err == nil {
		t.Fatal("expected an error for a reply without an orientation")
	}
}

// displayEntry builds a getdisplayinfo display in the shape devicectl reports it
func displayEntry(currentOrientation string, primary bool, displayType string) map[string]interface{} {
	return map[string]interface{}{
		"currentOrientation": currentOrientation,
		"nativeOrientation":  "rot0",
		"primary":            primary,
		"type":               map[string]interface{}{displayType: map[string]interface{}{}},
	}
}

func TestBuiltInDisplayRotation(t *testing.T) {
	testCases := []struct {
		name     string
		displays []interface{}
		want     DisplayRotation
		wantErr  bool
	}{
		{
			name:     "primary integrated display wins over a wireless one",
			displays: []interface{}{displayEntry("rot0", false, "wireless"), displayEntry("rot270", true, "integrated")},
			want:     DisplayRotation270,
		},
		{
			name:     "without a primary flag the first built-in display is used",
			displays: []interface{}{displayEntry("rot90", false, "wireless"), displayEntry("rot180", false, "integrated")},
			want:     DisplayRotation180,
		},
		{
			name: "displays marked external are skipped",
			displays: []interface{}{
				map[string]interface{}{"currentOrientation": "rot90", "external": true},
				map[string]interface{}{"currentOrientation": "rot0", "external": false},
			},
			want: DisplayRotation0,
		},
		{
			name:     "only wireless displays",
			displays: []interface{}{displayEntry("rot0", true, "wireless")},
			wantErr:  true,
		},
		{
			name:     "unknown orientation value",
			displays: []interface{}{displayEntry("sideways", true, "integrated")},
			wantErr:  true,
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			rotation, err := builtInDisplayRotation(map[string]interface{}{"displays": testCase.displays})
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %q", rotation)
				}
				return
			}
			if err != nil {
				t.Fatalf("builtInDisplayRotation: %v", err)
			}
			if rotation != testCase.want {
				t.Fatalf("rotation = %q, want %q", rotation, testCase.want)
			}
		})
	}
}
