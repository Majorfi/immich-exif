package exif

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const gpsMatchTolerance = 0.00001

// iptcTextLimits are the maximum lengths exiftool accepts for IPTC location
// text tags, taken from its IPTC tag table. The limit applies to bytes of the
// encoded IPTC charset: exiftool converts text to Latin-1 (one byte per
// character) unless the file sets CodedCharacterSet to UTF-8, where a cut can
// split a character and exiftool replaces the broken bytes with '.'.
var iptcTextLimits = map[string]int{
	"IPTC:City":                        32,
	"IPTC:Province-State":              32,
	"IPTC:Country-PrimaryLocationName": 64,
}

const minTimezoneOffsetMinutes = -12 * 60
const maxTimezoneOffsetMinutes = 14 * 60

var dateTimeFormats = []string{
	time.RFC3339,
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006:01:02 15:04:05",
	"2006:01:02 15:04:05.999999999",
	"2006:01:02 15:04:05Z07:00",
	"2006:01:02 15:04:05.999999999Z07:00",
}

func FloatMatch(existing any, expected float64) bool {
	if existing == nil {
		return false
	}
	v, ok := existing.(float64)
	if !ok {
		return false
	}
	return math.Abs(v-expected) < gpsMatchTolerance
}

func StringMatch(existing any, expected string) bool {
	if existing == nil {
		return false
	}
	s, ok := existing.(string)
	if !ok {
		return false
	}
	return strings.TrimSpace(s) == strings.TrimSpace(expected)
}

func DateTimeStringMatch(existing any, expected string) bool {
	if StringMatch(existing, expected) {
		return true
	}

	s, ok := existing.(string)
	if !ok {
		return false
	}

	existingTime, err := ParseDateTime(strings.TrimSpace(s))
	if err != nil {
		return false
	}

	expectedTime, err := ParseDateTime(strings.TrimSpace(expected))
	if err != nil {
		return false
	}

	return existingTime.Equal(expectedTime)
}

func IntMatch(existing any, expected int) bool {
	if existing == nil {
		return false
	}
	v, ok := existing.(float64)
	if !ok {
		return false
	}
	return int(v) == expected
}

func hasAnyTagValue(existing ExifTagMap, keys []string) bool {
	for _, key := range keys {
		if existing[key] != nil {
			return true
		}
	}
	return false
}

// iptcUTF8 reports whether the file declares UTF-8 IPTC text. The tag is read
// with -n, so CodedCharacterSet is the raw "ESC % G" marker; the decoded
// spelling is accepted too.
func iptcUTF8(existing ExifTagMap) bool {
	for _, key := range []string{"IPTC:CodedCharacterSet", "CodedCharacterSet"} {
		if StringMatch(existing[key], "\x1b%G") || StringMatch(existing[key], "UTF8") {
			return true
		}
	}
	return false
}

// truncateUTF8Bytes cuts value to at most limit UTF-8 bytes the way exiftool
// does, replacing the remaining bytes of a character split by the cut with '.'.
func truncateUTF8Bytes(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	var b strings.Builder
	rest := value[:limit]
	for len(rest) > 0 {
		r, size := utf8.DecodeRuneInString(rest)
		if r == utf8.RuneError && size == 1 {
			b.WriteByte('.')
		} else {
			b.WriteString(rest[:size])
		}
		rest = rest[size:]
	}
	return b.String()
}

// truncateIPTC shortens value to the tag's IPTC text limit the same way
// exiftool does. Tags without a known limit are returned unchanged.
func truncateIPTC(key, value string, utf8Charset bool) string {
	limit, ok := iptcTextLimits[key]
	if !ok {
		return value
	}
	if utf8Charset {
		return truncateUTF8Bytes(value, limit)
	}
	// Latin-1 encodes each character in one byte, so the byte limit is a
	// character limit. Exiftool replaces characters outside Latin-1 with '?'
	// without changing the length.
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit])
}

// expectedLocationValue returns the value exiftool stores for a location tag.
// IPTC tags are length-limited, so a longer Immich value is stored there
// truncated while the XMP copy keeps the full value.
func expectedLocationValue(key, expected string, existing ExifTagMap) string {
	return truncateIPTC(key, expected, iptcUTF8(existing))
}

// locationValueMatches reports whether existing holds expected for a location
// tag. An IPTC tag also matches the full untruncated value, so a file that
// already carries it is not rewritten just to shorten it.
func locationValueMatches(key string, existing any, expected string, tags ExifTagMap) bool {
	if StringMatch(existing, expected) {
		return true
	}
	if _, ok := iptcTextLimits[key]; !ok {
		return false
	}
	return StringMatch(existing, expectedLocationValue(key, expected, tags))
}

func AllLocationTagValuesMatch(existing ExifTagMap, strictKeys, fallbackKeys []string, expected string) bool {
	if hasAnyTagValue(existing, strictKeys) {
		for _, key := range strictKeys {
			if !locationValueMatches(key, existing[key], expected, existing) {
				return false
			}
		}
		return true
	}

	for _, key := range fallbackKeys {
		if existing[key] != nil {
			return StringMatch(existing[key], expected)
		}
	}

	return false
}

func ParseDateTime(s string) (time.Time, error) {
	for _, layout := range dateTimeFormats {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized datetime format: %s", s)
}

// resolveImmichLocation turns Immich's exifInfo.timeZone into a time.Location.
// Immich stores either an IANA name ("Europe/Rome") or a fixed offset spelled
// "UTC+2" / "UTC+02:30". Unknown or missing values return nil so callers keep
// the server's UTC anchoring.
func resolveImmichLocation(timeZone *string) *time.Location {
	if timeZone == nil {
		return nil
	}
	name := strings.TrimSpace(*timeZone)
	if name == "" {
		return nil
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return parseUTCOffsetLocation(name)
}

func parseUTCOffsetLocation(name string) *time.Location {
	s := strings.ToUpper(name)
	s = strings.TrimPrefix(s, "UTC")
	s = strings.TrimPrefix(s, "GMT")
	if s == "" {
		return time.UTC
	}

	sign := 1
	switch s[0] {
	case '+':
	case '-':
		sign = -1
	default:
		return nil
	}
	s = s[1:]

	hoursPart := s
	minutesPart := "0"
	if colon := strings.IndexByte(s, ':'); colon >= 0 {
		hoursPart = s[:colon]
		minutesPart = s[colon+1:]
	}
	hours, err := strconv.Atoi(hoursPart)
	if err != nil {
		return nil
	}
	minutes, err := strconv.Atoi(minutesPart)
	if err != nil {
		return nil
	}

	offsetSeconds := sign * (hours*3600 + minutes*60)
	if !OffsetSecondsArePlausible(offsetSeconds) {
		return nil
	}
	return time.FixedZone(name, offsetSeconds)
}

func BuildOffsetValues(offsetSeconds int) (string, int, bool) {
	offsetMinutes := int(math.Round(float64(offsetSeconds) / 60.0))
	sign := "+"
	if offsetMinutes < 0 {
		sign = "-"
		offsetMinutes = -offsetMinutes
	}

	hours := offsetMinutes / 60
	minutes := offsetMinutes % 60
	offsetStr := fmt.Sprintf("%s%02d:%02d", sign, hours, minutes)

	if minutes != 0 {
		return offsetStr, 0, false
	}

	tzHours := hours
	if sign == "-" {
		tzHours = -hours
	}
	return offsetStr, tzHours, true
}

func OffsetSecondsArePlausible(offsetSeconds int) bool {
	offsetMinutes := int(math.Round(float64(offsetSeconds) / 60.0))
	if offsetMinutes < minTimezoneOffsetMinutes || offsetMinutes > maxTimezoneOffsetMinutes {
		return false
	}

	if offsetMinutes < 0 {
		offsetMinutes = -offsetMinutes
	}
	minutePart := offsetMinutes % 60
	if minutePart != 0 && minutePart != 15 && minutePart != 30 && minutePart != 45 {
		return false
	}
	return true
}

func DeriveOffsetValuesForMissingOffset(existing ExifTagMap, expected string) (string, int, bool, bool) {
	immichTime, err := ParseDateTime(expected)
	if err != nil {
		return "", 0, false, false
	}
	existingDate := existing["DateTimeOriginal"]
	if existingDate == nil {
		return "", 0, false, false
	}

	existingTime, err := ParseDateTime(fmt.Sprintf("%v", existingDate))
	if err != nil {
		return "", 0, false, false
	}

	offsetSeconds := int(existingTime.Sub(immichTime).Seconds())
	if !OffsetSecondsArePlausible(offsetSeconds) {
		return "", 0, false, false
	}

	offsetStr, tzHours, hasWholeHour := BuildOffsetValues(offsetSeconds)
	return offsetStr, tzHours, hasWholeHour, true
}
