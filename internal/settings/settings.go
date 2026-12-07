// Package settings serves each owner's ntfy notification target (a topic
// on the homelab's own ntfy server), says how many of their devices take
// Web Push (internal/push), and keeps the zone coreban last saw for them.
// Their timezone is not a setting here: the gateway owns it (coregateway
// ADR-0005) and asserts it in each token's tz claim.
package settings

import (
	"errors"
	"fmt"
	"strings"
)

// Settings is one owner's notification settings. A nil NtfyTopic means no
// ntfy topic; with no PushDevices either, the owner has no notification
// target, so their reminders are not sent. Saved says the owner has saved
// their own; until then these are the defaults (no topic). Writes ignore
// it, PushDevices, and a timezone a client still sends.
type Settings struct {
	NtfyTopic *string `json:"ntfy_topic"`
	// PushDevices is how many of the owner's devices take Web Push.
	PushDevices int  `json:"push_devices"`
	Saved       bool `json:"saved"`
}

// HasTarget says the owner's reminders have somewhere to go.
func (s Settings) HasTarget() bool { return s.NtfyTopic != nil || s.PushDevices > 0 }

// TopicPrefix confines owners to coreban's own topics on the homelab ntfy
// server, where coreban's token may write to coreban-* and nothing else.
const TopicPrefix = "coreban-"

// maxTopicLen is ntfy's limit on a topic name, prefix included.
const maxTopicLen = 64

// invalid is a validation failure the owner can fix; its message says how
// and is shown to them as is.
func invalid(msg string) error { return errors.New(msg) }

// normalizeTopic trims topic and checks it is a bare coreban- topic name.
// Empty means no notification target and comes back nil.
func normalizeTopic(topic *string) (*string, error) {
	if topic == nil {
		return nil, nil
	}
	t := strings.TrimSpace(*topic)
	switch {
	case t == "":
		return nil, nil
	case strings.ContainsAny(t, "/:"):
		return nil, invalid("ntfy_topic must be a topic name, not a URL")
	case !strings.HasPrefix(t, TopicPrefix):
		return nil, invalid("ntfy_topic must start with " + TopicPrefix)
	case t == TopicPrefix:
		return nil, invalid("ntfy_topic must have a name after " + TopicPrefix)
	case len(t) > maxTopicLen:
		return nil, invalid(fmt.Sprintf("ntfy_topic must be at most %d characters", maxTopicLen))
	}
	for _, r := range t[len(TopicPrefix):] {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return nil, invalid("ntfy_topic may only use letters, digits, - and _")
		}
	}
	return &t, nil
}

// normalize checks v and returns it trimmed, ready to store. Every error it
// returns is a validation failure for the owner.
func normalize(v Settings) (Settings, error) {
	topic, err := normalizeTopic(v.NtfyTopic)
	if err != nil {
		return Settings{}, err
	}
	return Settings{NtfyTopic: topic}, nil
}
