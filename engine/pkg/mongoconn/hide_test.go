// cspell:ignore mongoconn

package mongoconn

import "testing"

func TestHide(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		text  string
		masks []string
		want  string
	}{
		{
			name:  "password that is a part of the scheme",
			text:  "dial: mongodb://u:mongo@db1/?token=secret refused",
			masks: []string{"mongo"},
			want:  "dial: *** refused",
		},
		{
			name:  "uri with white space and more of the URI after it",
			text:  "dial mongodb://u:one two@db/?appName=backup refused",
			masks: []string{"mongodb://u:one two@db"},
			want:  "dial *** refused",
		},
		{
			name:  "password with white space inside a URI",
			text:  "dial mongodb://u:one two@db/?a=b refused",
			masks: []string{"one two"},
			want:  "dial *** refused",
		},
		{
			name:  "password outside a URI",
			text:  "password pw 1, mongodb://u@db/",
			masks: []string{"pw 1"},
			want:  "password ***, ***",
		},
		{
			name: "scheme in upper case with srv",
			text: "dial MONGODB+SRV://u:p@db x",
			want: "dial *** x",
		},
		{
			name:  "text without secrets",
			text:  "plain text",
			masks: []string{"", "absent"},
			want:  "plain text",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := hide(tt.text, tt.masks); got != tt.want {
				t.Errorf("hide(%q, %q) = %q, want %q", tt.text, tt.masks, got, tt.want)
			}
		})
	}
}
