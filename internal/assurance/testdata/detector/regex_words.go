package sample

import "regexp"

func matcher() *regexp.Regexp {
	return regexp.MustCompile("hello|goodbye|sorry|thanks")
}
