// Evasion fixture: word-alternation regular expression.
package structregex

import "regexp"

var sentiment = regexp.MustCompile(`happy|sad|angry|excited`)

func Sentiment(text string) bool {
	return sentiment.MatchString(text)
}
