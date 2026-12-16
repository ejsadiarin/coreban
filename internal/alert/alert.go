// Package alert is how hard an owner's reminders get their attention
// (coregateway#208): the level they are sent at, their quiet hours, and the
// web app's address a tap on a notification opens.
package alert

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Level is how hard a notification gets attention. The phone decides what
// each sounds and feels like; coreban only names the level.
type Level string

const (
	// Silent is kept in the message list and never pushed.
	Silent Level = "silent"
	// Normal is an ordinary notification.
	Normal Level = "normal"
	// High also shows over whatever is on the screen.
	High Level = "high"
	// Emergency is ntfy's "max": the phone's longest vibration.
	Emergency Level = "emergency"
)

// Valid says l is one of the levels.
func (l Level) Valid() bool { return l == Silent || l == Normal || l == High || l == Emergency }

// Settings is one owner's alert settings.
type Settings struct {
	// Reminders is the level reminders are sent at.
	Reminders Level `json:"reminders"`
	// Quests is the level and the times of the two quest messages a day.
	Quests Quests `json:"quests"`
	Quiet  Quiet  `json:"quiet_hours"`
	// CoreURL is the web app's own address (scheme and host), which a tap
	// on an ntfy notification opens; nil until the web has saved one.
	CoreURL *string `json:"core_url"`
}

// Quests is how an owner's daily quest messages come: that the day's quests
// arrived, in the morning, and what is still open, in the evening.
type Quests struct {
	Level   Level `json:"level"`
	Morning Clock `json:"morning"`
	Evening Clock `json:"evening"`
}

// Quiet is the hours in which High and Emergency arrive as Normal. Nothing
// is delayed or dropped. The window may pass midnight.
type Quiet struct {
	On    bool  `json:"on"`
	Start Clock `json:"start"`
	End   Clock `json:"end"`
}

// Clock is a time of day as minutes after midnight, written "23:00".
type Clock int

func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", int(c)/60, int(c)%60) }

// MarshalText writes c as "23:00".
func (c Clock) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// UnmarshalText reads "23:00".
func (c *Clock) UnmarshalText(text []byte) error {
	t, err := time.Parse("15:04", string(text))
	if err != nil || len(text) != len("15:04") {
		return errors.New("a time of day must be written as HH:MM")
	}
	*c = Clock(t.Hour()*60 + t.Minute())
	return nil
}

// Default is an owner's settings until they save their own: Emergency, quest
// messages at 07:00 and 20:00, and quiet hours off.
func Default() Settings {
	return Settings{Reminders: Emergency, Quests: Quests{Level: Emergency, Morning: 7 * 60, Evening: 20 * 60},
		Quiet: Quiet{Start: 23 * 60, End: 7 * 60}}
}

// Contains says at, read on its own zone's clock, falls in quiet hours:
// from Start up to, but not at, End.
func (q Quiet) Contains(at time.Time) bool {
	if !q.On {
		return false
	}
	now := Clock(at.Hour()*60 + at.Minute())
	if q.Start < q.End {
		return now >= q.Start && now < q.End
	}
	return now >= q.Start || now < q.End
}

// LevelAt is the level something set to want goes out at now (in the owner's
// zone). One sent late is a catch-up, which never needs more than Normal.
func (s Settings) LevelAt(want Level, now time.Time, late bool) Level {
	if want != Silent && (late || s.Quiet.Contains(now)) {
		return Normal
	}
	return want
}

// normalize checks what an owner sent. Every error it returns is for them
// to read.
func normalize(s Settings) (Settings, error) {
	if !s.Reminders.Valid() {
		return Settings{}, errors.New(`reminders must be "silent", "normal", "high" or "emergency"`)
	}
	if !s.Quests.Level.Valid() {
		return Settings{}, errors.New(`quests.level must be "silent", "normal", "high" or "emergency"`)
	}
	if s.Quests.Morning >= s.Quests.Evening {
		return Settings{}, errors.New("the evening quest message must come after the morning one")
	}
	if s.Quiet.Start == s.Quiet.End {
		return Settings{}, errors.New("quiet_hours must start and end at different times")
	}
	if s.CoreURL == nil {
		return s, nil
	}
	u, err := url.Parse(strings.TrimSpace(*s.CoreURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return Settings{}, errors.New("core_url must be the web app's address, such as https://core.example.com")
	}
	origin := u.Scheme + "://" + u.Host
	if len(origin) > 255 {
		return Settings{}, errors.New("core_url is too long")
	}
	s.CoreURL = &origin
	return s, nil
}
