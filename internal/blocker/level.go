package blocker

import (
	"errors"
	"fmt"
)

// ErrInvalid is returned for an input that breaks a rule of the schema or of
// the broker. Its message names the field and the rule, never the text.
var ErrInvalid = errors.New("blocker: invalid input")

// Level says who may answer a blocker.
type Level uint8

// The levels, from the least to the most human.
const (
	LevelA Level = iota + 1 // a rule
	LevelB                  // the judgment model
	LevelC                  // a manager agent or a person
	LevelD                  // only a person
)

// ParseLevel returns the level named "A" to "D".
func ParseLevel(s string) (Level, error) {
	if len(s) == 1 && s[0] >= 'A' && s[0] <= 'D' {
		return Level(s[0]-'A') + LevelA, nil
	}
	return 0, fmt.Errorf("%w: level is not one of A, B, C, D", ErrInvalid)
}

// String returns the level's letter, or "?" for a level that is not set.
func (l Level) String() string {
	if l < LevelA || l > LevelD {
		return "?"
	}
	return string(rune('A' + l - LevelA))
}
