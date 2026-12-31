package web

import (
	"net/url"
	"regexp"
)

var albumListPath = regexp.MustCompile(`^/a/[a-z0-9][a-z0-9-]*$`)
var similarListPath = regexp.MustCompile(`^/f/[A-Za-z0-9_-]+/similar$`)
var duplicateListPath = regexp.MustCompile(`^/duplicates(/[a-z0-9][a-z0-9-]*)?$`)

func photoListReturn(u *url.URL, id string) (back, label string) {
	if u == nil || u.Fragment != "file-"+id {
		return "", ""
	}
	switch {
	case u.Path == "/favorites":
		label = "Back to favorites"
	case u.Path == sharedPath:
		label = "Back to recent photos"
	case albumListPath.MatchString(u.Path):
		label = "Back to album"
	case similarListPath.MatchString(u.Path):
		label = "Back to similar photos"
	case u.Path == "/duplicates/lookalikes":
		label = "Back to photos that look alike"
	case u.Path == "/duplicates/blurry":
		label = "Back to blurry photos"
	case duplicateListPath.MatchString(u.Path):
		label = "Back to duplicate uploads"
	default:
		return "", ""
	}
	return u.String(), label
}
