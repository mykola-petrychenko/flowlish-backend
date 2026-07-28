package domain

import "fmt"

type Level int

const (
	UnknownLevel Level = iota
	A1
	A2
	B1
	B2
)

var AllLevels = []Level{A1, A2, B1, B2}

func (l Level) String() string {
	switch l {
	case A1:
		return "A1"
	case A2:
		return "A2"
	case B1:
		return "B1"
	case B2:
		return "B2"
	default:
		return "unknown"
	}
}

func ParseLevel(s string) (Level, error) {
	switch s {
	case "A1":
		return A1, nil
	case "A2":
		return A2, nil
	case "B1":
		return B1, nil
	case "B2":
		return B2, nil
	default:
		return UnknownLevel, fmt.Errorf("invalid level: %q", s)
	}
}

func (l Level) MarshalJSON() ([]byte, error) {
	return []byte(`"` + l.String() + `"`), nil
}

func (l *Level) UnmarshalJSON(data []byte) error {
	s := string(data)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}

	parsed, err := ParseLevel(s)
	if err != nil {
		return err
	}
	*l = parsed
	return nil
}
