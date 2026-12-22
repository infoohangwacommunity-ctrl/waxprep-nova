package recurrence

import (
	"fmt"
	"time"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/faults"
)

// The stored representation of the local types. The shapes are fixed and
// strict on purpose: a local value crosses the persistence boundary as
// exactly "YYYY-MM-DD", "HH:MM:SS" or "YYYY-MM-DDTHH:MM:SS", never with an
// offset, a fraction or a zone, because local intent is stored and instants
// are always re-derived from the zone instead.

// MarshalJSON renders the date as the fixed stored shape YYYY-MM-DD. The
// zero date — the grammar's "no end date" — renders as null, following the
// same convention the standard library uses for a zero time.Time.
func (d LocalDate) MarshalJSON() ([]byte, error) {
	if d == (LocalDate{}) {
		return []byte(jsonNull), nil
	}
	if err := checkDateShape(d); err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf(quotedDateFormat, d.Year, d.Month, d.Day)), nil
}

// UnmarshalJSON accepts exactly the stored shape YYYY-MM-DD, or null for the
// zero date, and refuses anything else: offsets, partial dates, out-of-range
// fields and padded variants are all rejected rather than guessed.
func (d *LocalDate) UnmarshalJSON(data []byte) error {
	if string(data) == jsonNull {
		*d = LocalDate{}
		return nil
	}
	year, month, day, err := parseLocalDateBytes(data)
	if err != nil {
		return err
	}
	*d = LocalDate{Year: year, Month: month, Day: day}
	return nil
}

// MarshalJSON renders the clock as the fixed stored shape HH:MM:SS.
func (c LocalClock) MarshalJSON() ([]byte, error) {
	if err := checkClockShape(c); err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf(quotedClockFormat, c.Hour, c.Minute, c.Second)), nil
}

// UnmarshalJSON accepts exactly the stored shape HH:MM:SS and refuses
// anything else, including fractions and out-of-range fields.
func (c *LocalClock) UnmarshalJSON(data []byte) error {
	if string(data) == jsonNull {
		*c = LocalClock{}
		return nil
	}
	hour, minute, second, err := parseLocalClockBytes(data)
	if err != nil {
		return err
	}
	*c = LocalClock{Hour: hour, Minute: minute, Second: second}
	return nil
}

// MarshalJSON renders the local date-time as the fixed stored shape
// YYYY-MM-DDTHH:MM:SS. The zero value renders as null so a rule set can be
// encoded before its start is chosen and still decode to the same value.
func (l LocalDateTime) MarshalJSON() ([]byte, error) {
	if l == (LocalDateTime{}) {
		return []byte(jsonNull), nil
	}
	if err := checkDateShape(l.Date); err != nil {
		return nil, err
	}
	if err := checkClockShape(l.Clock); err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf(quotedDateTimeFormat,
		l.Date.Year, l.Date.Month, l.Date.Day,
		l.Clock.Hour, l.Clock.Minute, l.Clock.Second)), nil
}

// UnmarshalJSON accepts exactly the stored shape YYYY-MM-DDTHH:MM:SS, or
// null for the zero value, and refuses everything else: offsets, zone
// suffixes, fractional seconds, missing seconds and out-of-range fields.
// The composite token is one quoted string, so the date and clock bodies are
// read in place at their fixed offsets; neither part carries a quote of its
// own inside the date-time token.
func (l *LocalDateTime) UnmarshalJSON(data []byte) error {
	if string(data) == jsonNull {
		*l = LocalDateTime{}
		return nil
	}
	if len(data) != dateTimeByteLen || data[0] != quoteByte || data[len(data)-1] != quoteByte {
		return localFormatFault("a local date-time does not match the stored format")
	}
	body := data[1 : len(data)-1]
	if body[dateBodyLen] != dateTimeSep {
		return localFormatFault("a local date-time does not match the stored format")
	}
	year, month, day, err := parseDateBody(body[:dateBodyLen])
	if err != nil {
		return err
	}
	hour, minute, second, err := parseClockBody(body[dateBodyLen+1:])
	if err != nil {
		return err
	}
	*l = LocalDateTime{
		Date:  LocalDate{Year: year, Month: month, Day: day},
		Clock: LocalClock{Hour: hour, Minute: minute, Second: second},
	}
	return nil
}

// The byte lengths of the stored shapes. A quoted date is 12 bytes and a
// quoted clock 10, quotes included; a quoted date-time is 21, and the
// separator between the date body and the clock body is the single letter
// T at the fixed position inside it.
const (
	dateBodyLen     = 10
	clockBodyLen    = 8
	dateByteLen     = dateBodyLen + 2
	clockByteLen    = clockBodyLen + 2
	dateTimeByteLen = dateBodyLen + 1 + clockBodyLen + 2
	quoteByte       = '"'
	dateTimeSep     = 'T'
	dashByte        = '-'
	colonByte       = ':'
)

// The quoted format strings of the stored shapes. They are numeric layouts,
// not words: the marshalers emit them and nothing ever compares against them.
const (
	quotedDateFormat     = `"%04d-%02d-%02d"`
	quotedClockFormat    = `"%02d:%02d:%02d"`
	quotedDateTimeFormat = `"%04d-%02d-%02dT%02d:%02d:%02d"`
)

// localFormatFault builds the format-layer fault: a fixed technical detail,
// never the offending bytes.
func localFormatFault(detail string) error {
	return faults.New(faults.CategoryValidation, faultLocalFormat, detail)
}

// checkDateShape proves a date is renderable in the stored shape: a four
// digit year and in-range calendar fields.
func checkDateShape(d LocalDate) error {
	switch {
	case d.Year < minSupportedYear || d.Year > maxSupportedYear:
		return localFormatFault("a local year is outside the encodable range")
	case d.Month < time.January || d.Month > time.December:
		return localFormatFault("a local month is outside the encodable range")
	case d.Day < 1 || d.Day > 31:
		return localFormatFault("a local day is outside the encodable range")
	}
	return nil
}

// checkClockShape proves a clock is renderable in the stored shape.
func checkClockShape(c LocalClock) error {
	switch {
	case c.Hour < 0 || c.Hour > 23:
		return localFormatFault("a local hour is outside the encodable range")
	case c.Minute < 0 || c.Minute > 59:
		return localFormatFault("a local minute is outside the encodable range")
	case c.Second < 0 || c.Second > 59:
		return localFormatFault("a local second is outside the encodable range")
	}
	return nil
}

// parseLocalDateBytes reads exactly "YYYY-MM-DD" from a quoted JSON token,
// rejecting every other byte sequence and every out-of-range field.
func parseLocalDateBytes(data []byte) (int, time.Month, int, error) {
	if len(data) != dateByteLen || data[0] != quoteByte || data[len(data)-1] != quoteByte {
		return 0, 0, 0, localFormatFault("a local date does not match the stored format")
	}
	return parseDateBody(data[1 : len(data)-1])
}

// parseDateBody reads exactly the ten body bytes YYYY-MM-DD, without the
// quotes, so the date-time token can share the same strict field checks at
// its own fixed offsets.
func parseDateBody(body []byte) (int, time.Month, int, error) {
	if len(body) != dateBodyLen {
		return 0, 0, 0, localFormatFault("a local date does not match the stored format")
	}
	if body[4] != dashByte || body[7] != dashByte {
		return 0, 0, 0, localFormatFault("a local date does not match the stored format")
	}
	year, ok := fourDigits(body[0], body[1], body[2], body[3])
	if !ok {
		return 0, 0, 0, localFormatFault("a local year does not match the stored format")
	}
	month, ok := twoDigits(body[5], body[6])
	if !ok {
		return 0, 0, 0, localFormatFault("a local month does not match the stored format")
	}
	day, ok := twoDigits(body[8], body[9])
	if !ok {
		return 0, 0, 0, localFormatFault("a local day does not match the stored format")
	}
	if year < minSupportedYear {
		return 0, 0, 0, localFormatFault("a local year is outside the encodable range")
	}
	if month < int(time.January) || month > int(time.December) {
		return 0, 0, 0, localFormatFault("a local month is outside the encodable range")
	}
	if day < 1 || day > 31 {
		return 0, 0, 0, localFormatFault("a local day is outside the encodable range")
	}
	return year, time.Month(month), day, nil
}

// parseLocalClockBytes reads exactly "HH:MM:SS" from a quoted JSON token,
// rejecting every other byte sequence and every out-of-range field.
func parseLocalClockBytes(data []byte) (int, int, int, error) {
	if len(data) != clockByteLen || data[0] != quoteByte || data[len(data)-1] != quoteByte {
		return 0, 0, 0, localFormatFault("a local clock does not match the stored format")
	}
	return parseClockBody(data[1 : len(data)-1])
}

// parseClockBody reads exactly the eight body bytes HH:MM:SS, without the
// quotes, so the date-time token can share the same strict field checks at
// its own fixed offsets.
func parseClockBody(body []byte) (int, int, int, error) {
	if len(body) != clockBodyLen {
		return 0, 0, 0, localFormatFault("a local clock does not match the stored format")
	}
	if body[2] != colonByte || body[5] != colonByte {
		return 0, 0, 0, localFormatFault("a local clock does not match the stored format")
	}
	hour, ok := twoDigits(body[0], body[1])
	if !ok {
		return 0, 0, 0, localFormatFault("a local hour does not match the stored format")
	}
	minute, ok := twoDigits(body[3], body[4])
	if !ok {
		return 0, 0, 0, localFormatFault("a local minute does not match the stored format")
	}
	second, ok := twoDigits(body[6], body[7])
	if !ok {
		return 0, 0, 0, localFormatFault("a local second does not match the stored format")
	}
	if hour > 23 {
		return 0, 0, 0, localFormatFault("a local hour is outside the encodable range")
	}
	if minute > 59 {
		return 0, 0, 0, localFormatFault("a local minute is outside the encodable range")
	}
	if second > 59 {
		return 0, 0, 0, localFormatFault("a local second is outside the encodable range")
	}
	return hour, minute, second, nil
}

// twoDigits reads exactly two decimal digits, so zero padding is enforced
// and anything with a sign, a space or a fraction is refused.
func twoDigits(a, b byte) (int, bool) {
	if !isDigitByte(a) || !isDigitByte(b) {
		return 0, false
	}
	return int(a-'0')*10 + int(b-'0'), true
}

// fourDigits reads exactly four decimal digits.
func fourDigits(a, b, c, d byte) (int, bool) {
	if !isDigitByte(a) || !isDigitByte(b) || !isDigitByte(c) || !isDigitByte(d) {
		return 0, false
	}
	return int(a-'0')*1000 + int(b-'0')*100 + int(c-'0')*10 + int(d-'0'), true
}

// isDigitByte reports whether b is an ASCII digit.
func isDigitByte(b byte) bool {
	return b >= '0' && b <= '9'
}
