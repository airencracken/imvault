package web

import (
	"net/url"
	"regexp"
)

var albumListPath = regexp.MustCompile(`^/a/[a-z0-9][a-z0-9-]*$`)

func photoListReturn(u *url.URL, id string) (back, label string) {
	if u == nil || u.Fragment != "file-"+id {
		return "", ""
	}
	switch {
	case u.Path == "/favorites":
		label = "Back to favorites"
	case u.Path == "/recent":
		label = "Back to recent photos"
	case albumListPath.MatchString(u.Path):
		label = "Back to album"
	default:
		return "", ""
	}
	return u.String(), label
}
