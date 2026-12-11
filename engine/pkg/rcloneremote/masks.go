// cspell:ignore rcloneremote userinfo webdav

// Package rcloneremote is documented in rcloneremote.go.
package rcloneremote

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/rclone/rclone/fs"

	"github.com/megalomania428/mega-doub/pkg/mask"
)

// keyHeaders is the option of the HTTP headers of the backends webdav and http: a CSV
// list of pairs of a name and a value.
const keyHeaders = "headers"

// secretMasks returns the masks of the value of the secret: the value, the items of a
// list and the list in CSV as rclone writes them, and the password of a user:pass@ part.
func secretMasks(info *fs.RegInfo, name, value string) []string {
	if value == "" {
		return nil
	}
	masks := []string{value}
	if name == keyToken {
		masks = append(masks, tokenMasks(value)...)
	}
	if opt := info.Options.Get(name); opt != nil {
		switch opt.Default.(type) {
		case fs.CommaSepList:
			masks = append(masks, listMasks[fs.CommaSepList](name, value)...)
		case fs.SpaceSepList:
			masks = append(masks, listMasks[fs.SpaceSepList](name, value)...)
		}
	}
	if strings.Contains(value, "@") {
		masks = append(masks, passwordMasks(value)...)
	}
	return masks
}

// tokenMasks returns the values of the fields access_token and refresh_token of the OAuth
// token in JSON, plain and as a query value; a value that is not such a token has none.
func tokenMasks(value string) []string {
	var fields struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal([]byte(value), &fields) != nil {
		return nil
	}
	var masks []string
	for _, v := range []string{fields.AccessToken, fields.RefreshToken} {
		if v != "" {
			masks = append(masks, v, url.QueryEscape(v))
		}
	}
	return masks
}

// listMasks returns the items of the list value of the type L and their CSV forms, the
// whole list in the CSV form of rclone; of the headers only the values of the pairs, the
// second item of each.
func listMasks[L interface {
	~[]string
	String() string
}, P interface {
	*L
	Set(string) error
}](name, value string) []string {
	var list L
	if P(&list).Set(value) != nil {
		return nil
	}
	masks := []string{list.String()}
	for i, item := range list {
		if name == keyHeaders && i%2 == 0 {
			continue
		}
		masks = append(masks, item, L{item}.String())
	}
	return masks
}

// passwordMasks returns the password of the userinfo of the value as an URL: decoded, as
// written and as url.URL.String writes it, and the password of a proxy address.
func passwordMasks(value string) []string {
	var masks []string
	if u, err := url.Parse(value); err == nil && u.User != nil {
		if password, ok := u.User.Password(); ok {
			masks = append(masks, password)
		}
		if _, canonical, ok := strings.Cut(u.User.String(), ":"); ok {
			masks = append(masks, canonical)
		}
	}
	if _, rest, ok := strings.Cut(value, "://"); ok {
		authority, _, _ := strings.Cut(rest, "/")
		authority, _, _ = strings.Cut(authority, "?")
		authority, _, _ = strings.Cut(authority, "#")
		if i := strings.LastIndex(authority, "@"); i >= 0 {
			if _, raw, ok := strings.Cut(authority[:i], ":"); ok {
				masks = append(masks, raw)
			}
		}
	}
	// A proxy address user:password@host:port splits at the first @ and then at the first
	// colon, unless that colon starts the :// of a scheme.
	credentials, _, _ := strings.Cut(value, "@")
	if _, password, ok := strings.Cut(credentials, ":"); ok &&
		!strings.HasPrefix(password, "//") {
		masks = append(masks, password)
	}
	return masks
}

// quotedMasks returns the masks and the forms of those of them that rclone prints with
// %q, in Go quotes without the outer ones.
func quotedMasks(masks []string) []string {
	all := slices.Clone(masks)
	for _, m := range masks {
		if q := strconv.Quote(m); q[1:len(q)-1] != m {
			all = append(all, q[1:len(q)-1])
		}
	}
	return all
}

// kinds are the errors that a masked error still matches with errors.Is.
var kinds = []error{context.Canceled, context.DeadlineExceeded, fs.ErrorDirNotFound}

// maskedError is an error of rclone with the masks applied to its text. Unwrap returns a
// copy with the same masked text, never the error of rclone, and errors.Is matches its
// kinds.
type maskedError struct {
	text    string
	matches []error
}

// maskError returns err with the masks applied to its text, nil for nil.
func maskError(err error, masks []string) error {
	if err == nil {
		return nil
	}
	masked := &maskedError{text: mask.Apply(mask.ApplyParams(err.Error()), masks)}
	for _, kind := range kinds {
		if errors.Is(err, kind) {
			masked.matches = append(masked.matches, kind)
		}
	}
	return masked
}

func (e *maskedError) Error() string {
	return e.text
}

func (e *maskedError) Unwrap() error {
	return errors.New(e.text)
}

func (e *maskedError) Is(target error) bool {
	for _, kind := range e.matches {
		if kind == target {
			return true
		}
	}
	return false
}
