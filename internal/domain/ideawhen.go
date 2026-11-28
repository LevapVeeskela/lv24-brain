package domain

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// IdeaWhen is a parsed natural-language due: a timed instant or an all-day
// local date, never both.
type IdeaWhen struct {
	DueAt   *time.Time
	DueDate string
}

// ideaWhenUnit is the unit of an "in N ..." / "через N ..." offset.
type ideaWhenUnit int

const (
	ideaWhenHours ideaWhenUnit = iota + 1
	ideaWhenDays
	ideaWhenWeeks
)

const (
	// ideaWhenMaxPhraseTokens bounds the trailing phrase ExtractIdeaWhen tries;
	// the longest form ("на через 2 дня в 9:00") has six tokens.
	ideaWhenMaxPhraseTokens = 6
	// ideaWhenMaxDays caps every relative offset at about ten years.
	ideaWhenMaxDays = 3650
)

// ideaWhenRelativeDays are the day words with a fixed offset from today.
var ideaWhenRelativeDays = map[string]int{
	"today": 0, "tomorrow": 1,
	"сегодня": 0, "завтра": 1, "послезавтра": 2,
}

// ideaWhenWeekdays are the weekday names and abbreviations (en + ru,
// including the accusative forms used after "в").
var ideaWhenWeekdays = map[string]time.Weekday{
	"monday": time.Monday, "mon": time.Monday,
	"tuesday": time.Tuesday, "tue": time.Tuesday, "tues": time.Tuesday,
	"wednesday": time.Wednesday, "wed": time.Wednesday,
	"thursday": time.Thursday, "thu": time.Thursday, "thur": time.Thursday, "thurs": time.Thursday,
	"friday": time.Friday, "fri": time.Friday,
	"saturday": time.Saturday, "sat": time.Saturday,
	"sunday": time.Sunday, "sun": time.Sunday,
	"понедельник": time.Monday, "пн": time.Monday,
	"вторник": time.Tuesday, "вт": time.Tuesday,
	"среда": time.Wednesday, "среду": time.Wednesday, "ср": time.Wednesday,
	"четверг": time.Thursday, "чт": time.Thursday,
	"пятница": time.Friday, "пятницу": time.Friday, "пт": time.Friday,
	"суббота": time.Saturday, "субботу": time.Saturday, "сб": time.Saturday,
	"воскресенье": time.Sunday, "вс": time.Sunday,
}

// ideaWhenUnits maps the unit words of a relative offset.
var ideaWhenUnits = map[string]ideaWhenUnit{
	"h": ideaWhenHours, "hr": ideaWhenHours, "hrs": ideaWhenHours, "hour": ideaWhenHours, "hours": ideaWhenHours,
	"ч": ideaWhenHours, "час": ideaWhenHours, "часа": ideaWhenHours, "часов": ideaWhenHours,
	"d": ideaWhenDays, "day": ideaWhenDays, "days": ideaWhenDays,
	"д": ideaWhenDays, "дн": ideaWhenDays, "день": ideaWhenDays, "дня": ideaWhenDays, "дней": ideaWhenDays,
	"w": ideaWhenWeeks, "wk": ideaWhenWeeks, "wks": ideaWhenWeeks, "week": ideaWhenWeeks, "weeks": ideaWhenWeeks,
	"нед": ideaWhenWeeks, "неделя": ideaWhenWeeks, "недели": ideaWhenWeeks, "недель": ideaWhenWeeks, "неделю": ideaWhenWeeks,
}

// ideaWhenLeading are the optional prepositions before a phrase ("on fri",
// "в пн"); ideaWhenTimeLinks are the optional words before the time.
var (
	ideaWhenLeading   = map[string]bool{"on": true, "by": true, "at": true, "due": true, "в": true, "во": true, "до": true, "к": true, "ко": true, "на": true}
	ideaWhenTimeLinks = map[string]bool{"at": true, "в": true, "во": true}
)

// ParseIdeaWhen parses a natural-language due (en + ru) on the calendar of
// loc (the machine zone when nil). The grammar is an optional preposition,
// then one day part — today, tomorrow, сегодня, завтра, послезавтра, a
// weekday (the next occurrence; today's weekday means a week ahead),
// "next week" (the next Monday strictly after today, the weekday rule for
// Monday), or "in N d|w" /
// "через N дн|нед" — and an optional time (HH:MM or a bare hour H). "in N h" /
// "через N ч" is a timed due N hours from now and takes no time. A day part
// alone is an all-day date; with a time it is timed in loc, even when that
// time today has passed. The parser is pure: now and loc are its only inputs.
func ParseIdeaWhen(text string, now time.Time, loc *time.Location) (IdeaWhen, error) {
	if loc == nil {
		loc = time.Local
	}
	when, err := parseIdeaWhenTokens(strings.Fields(strings.ToLower(text)), now.In(loc), loc)
	if err != nil {
		return IdeaWhen{}, NewValidationError("idea.due", fmt.Sprintf("%q: %s", strings.TrimSpace(text), err))
	}
	return when, nil
}

func parseIdeaWhenTokens(tokens []string, now time.Time, loc *time.Location) (IdeaWhen, error) {
	if len(tokens) > 0 && ideaWhenLeading[tokens[0]] {
		tokens = tokens[1:]
	}
	if len(tokens) == 0 {
		return IdeaWhen{}, fmt.Errorf("no date")
	}
	head := tokens[0]
	switch {
	case head == "in" || head == "через":
		amount, unit, rest, err := parseIdeaWhenAmount(tokens[1:])
		if err != nil {
			return IdeaWhen{}, err
		}
		if unit == ideaWhenHours {
			if len(rest) > 0 {
				return IdeaWhen{}, fmt.Errorf("an hour offset takes no time of day")
			}
			// Absolute arithmetic stays exact across DST; only the display
			// zone is loc.
			due := now.Add(time.Duration(amount) * time.Hour).Truncate(time.Minute).In(loc)
			return IdeaWhen{DueAt: &due}, nil
		}
		if unit == ideaWhenWeeks {
			amount *= 7
		}
		return finishIdeaWhen(now, amount, rest, loc)
	case head == "next" && len(tokens) > 1 && tokens[1] == "week":
		return finishIdeaWhen(now, ideaWhenWeekdayOffset(now, time.Monday), tokens[2:], loc)
	}
	if offset, ok := ideaWhenRelativeDays[head]; ok {
		return finishIdeaWhen(now, offset, tokens[1:], loc)
	}
	if weekday, ok := ideaWhenWeekdays[head]; ok {
		return finishIdeaWhen(now, ideaWhenWeekdayOffset(now, weekday), tokens[1:], loc)
	}
	return IdeaWhen{}, fmt.Errorf("want today, tomorrow, a weekday, next week or in N d|h|w")
}

// ideaWhenWeekdayOffset is the day offset of the next weekday strictly after
// today: 1..7, so today's weekday is a week ahead.
func ideaWhenWeekdayOffset(now time.Time, weekday time.Weekday) int {
	offset := (int(weekday) - int(now.Weekday()) + 7) % 7
	if offset == 0 {
		offset = 7
	}
	return offset
}

// parseIdeaWhenAmount reads "N unit" or "Nunit" and returns the tokens after it.
func parseIdeaWhenAmount(tokens []string) (int, ideaWhenUnit, []string, error) {
	if len(tokens) == 0 {
		return 0, 0, nil, fmt.Errorf("want a number and a unit")
	}
	first := tokens[0]
	split := strings.IndexFunc(first, func(r rune) bool { return r < '0' || r > '9' })
	digits, unitWord, rest := first, "", tokens[1:]
	if split >= 0 {
		digits, unitWord = first[:split], first[split:]
	} else if len(rest) > 0 {
		unitWord, rest = rest[0], rest[1:]
	}
	if digits == "" || len(digits) > 6 {
		return 0, 0, nil, fmt.Errorf("want a positive number")
	}
	amount, err := strconv.Atoi(digits)
	if err != nil || amount < 1 {
		return 0, 0, nil, fmt.Errorf("want a positive number")
	}
	unit, ok := ideaWhenUnits[unitWord]
	if !ok {
		return 0, 0, nil, fmt.Errorf("want a unit: d, h or w (дн, ч, нед)")
	}
	limit := ideaWhenMaxDays
	switch unit {
	case ideaWhenHours:
		limit = ideaWhenMaxDays * 24
	case ideaWhenWeeks:
		limit = ideaWhenMaxDays / 7
	}
	if amount > limit {
		return 0, 0, nil, fmt.Errorf("offset is too far ahead")
	}
	return amount, unit, rest, nil
}

// finishIdeaWhen turns a day offset and the optional time tokens into a due.
func finishIdeaWhen(now time.Time, offset int, tokens []string, loc *time.Location) (IdeaWhen, error) {
	// Noon keeps the calendar arithmetic clear of midnight DST gaps.
	day := time.Date(now.Year(), now.Month(), now.Day()+offset, 12, 0, 0, 0, loc)
	if len(tokens) == 0 {
		return IdeaWhen{DueDate: day.Format(IdeaDateLayout)}, nil
	}
	if ideaWhenTimeLinks[tokens[0]] {
		tokens = tokens[1:]
	}
	if len(tokens) != 1 {
		return IdeaWhen{}, fmt.Errorf("want one time of day, HH:MM or H")
	}
	hour, minute, err := parseIdeaWhenClock(tokens[0])
	if err != nil {
		return IdeaWhen{}, err
	}
	due := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc)
	return IdeaWhen{DueAt: &due}, nil
}

// parseIdeaWhenClock reads H, HH, H:MM or HH:MM on a 24-hour clock.
func parseIdeaWhenClock(text string) (int, int, error) {
	hourText, minuteText, hasMinutes := strings.Cut(text, ":")
	hour, err := parseIdeaWhenNumber(hourText, 1, 2, 23)
	if err != nil {
		return 0, 0, fmt.Errorf("time %q: want HH:MM or H", text)
	}
	if !hasMinutes {
		return hour, 0, nil
	}
	minute, err := parseIdeaWhenNumber(minuteText, 2, 2, 59)
	if err != nil {
		return 0, 0, fmt.Errorf("time %q: want HH:MM or H", text)
	}
	return hour, minute, nil
}

func parseIdeaWhenNumber(text string, minDigits, maxDigits, maxValue int) (int, error) {
	if len(text) < minDigits || len(text) > maxDigits {
		return 0, fmt.Errorf("bad length")
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not a number")
		}
	}
	value, err := strconv.Atoi(text)
	if err != nil || value > maxValue {
		return 0, fmt.Errorf("out of range")
	}
	return value, nil
}

// ExtractIdeaWhen splits a trailing natural-language due off a title: "Call
// Bob fri 9:00" is "Call Bob" due Friday 09:00. Only a trailing phrase is
// tried, longest first. ok is false, and the title comes back unchanged, when
// no trailing phrase parses, when the phrase is the whole title (a title is
// never left empty), or when the rest still holds a day word ("Move friday
// meeting to monday") so the phrase is ambiguous.
func ExtractIdeaWhen(title string, now time.Time, loc *time.Location) (string, IdeaWhen, bool) {
	starts, fields := ideaWhenFields(title)
	longest := min(len(fields), ideaWhenMaxPhraseTokens)
	for n := longest; n >= 1; n-- {
		first := len(fields) - n
		phrase := strings.TrimRight(strings.Join(fields[first:], " "), ideaWhenTrailingPunct)
		when, err := ParseIdeaWhen(phrase, now, loc)
		if err != nil {
			continue
		}
		rest := strings.TrimRightFunc(title[:starts[first]], func(r rune) bool {
			return unicode.IsSpace(r) || strings.ContainsRune(",;:-–—", r)
		})
		if strings.TrimSpace(rest) == "" || ideaWhenHasDayWord(fields[:first]) {
			return title, IdeaWhen{}, false
		}
		return rest, when, true
	}
	return title, IdeaWhen{}, false
}

// ideaWhenTrailingPunct is stripped from the end of a candidate phrase, so
// "Call Bob tomorrow." extracts.
const ideaWhenTrailingPunct = ".,;:!"

// ideaWhenFields splits on white space and keeps each field's byte offset.
func ideaWhenFields(text string) ([]int, []string) {
	var starts []int
	var fields []string
	start := -1
	for i, r := range text {
		if unicode.IsSpace(r) {
			if start >= 0 {
				starts, fields = append(starts, start), append(fields, text[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		starts, fields = append(starts, start), append(fields, text[start:])
	}
	return starts, fields
}

func ideaWhenHasDayWord(fields []string) bool {
	for _, field := range fields {
		word := strings.ToLower(strings.TrimFunc(field, func(r rune) bool { return !unicode.IsLetter(r) }))
		if _, ok := ideaWhenRelativeDays[word]; ok {
			return true
		}
		if _, ok := ideaWhenWeekdays[word]; ok {
			return true
		}
	}
	return false
}
