package domain

import "fmt"

type PartOfSpeech int

const (
	UnknownPartOfSpeech PartOfSpeech = iota
	Noun
	Verb
	Adjective
	Adverb
)

func (p PartOfSpeech) String() string {
	switch p {
	case Noun:
		return "noun"
	case Verb:
		return "verb"
	case Adjective:
		return "adjective"
	case Adverb:
		return "adverb"
	default:
		return "unknown"
	}
}

func ParsePartOfSpeech(s string) (PartOfSpeech, error) {
	switch s {
	case "noun":
		return Noun, nil
	case "verb":
		return Verb, nil
	case "adjective":
		return Adjective, nil
	case "adverb":
		return Adverb, nil
	default:
		return UnknownPartOfSpeech, fmt.Errorf("invalid part of speech: %q", s)
	}
}

func (p PartOfSpeech) MarshalJSON() ([]byte, error) {
	return []byte(`"` + p.String() + `"`), nil
}

func (p *PartOfSpeech) UnmarshalJSON(data []byte) error {
	s := string(data)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}

	parsed, err := ParsePartOfSpeech(s)
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}
