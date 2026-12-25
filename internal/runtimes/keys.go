package runtimes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/desklet-io/desklet/internal/gateway"
	"github.com/desklet-io/desklet/internal/hoststate"
)

const maxKey = 1024

var ErrNoKey = errors.New("no model key is stored on this computer")

func (s Spec) SaveKey(dir *hoststate.Dir, kind gateway.KeyKind, value string) error {
	if _, ok := s.KeyEnv[kind]; !ok || kind == gateway.KeyChatGPT {
		return fmt.Errorf("%s does not take a key of the kind %s", s.Name, kind)
	}
	if value == "" {
		return errors.New("the key is empty")
	}
	return dir.SaveKey(s.ID, hoststate.Key{Kind: string(kind), Value: value, SavedAt: time.Now().UTC()})
}

func (s Spec) KeyKindOf(value string) (gateway.KeyKind, error) {
	var kind gateway.KeyKind
	best := 0
	for k, prefix := range s.KeyPrefixes {
		if len(prefix) > best && len(value) > len(prefix) && strings.HasPrefix(value, prefix) {
			kind, best = k, len(prefix)
		}
	}
	if kind != "" && len(value) <= maxKey && !strings.ContainsFunc(value, notKeyRune) {
		return kind, nil
	}
	if kind != "" {
		return "", fmt.Errorf("this %s key has spaces or hidden characters, or is longer than %d characters: "+
			"copy it again", s.Name, maxKey)
	}

	prefixes := make([]string, 0, len(s.KeyPrefixes))
	for _, p := range s.KeyPrefixes {
		prefixes = append(prefixes, p)
	}
	slices.Sort(prefixes)
	return "", fmt.Errorf("this is not a %s key: a %s key starts with %s", s.Name, s.Name, strings.Join(prefixes, " or "))
}

func notKeyRune(r rune) bool {
	return r > unicode.MaxASCII || !unicode.IsPrint(r) || unicode.IsSpace(r)
}

func (s Spec) StoredKind(dir *hoststate.Dir) (gateway.KeyKind, error) {
	k, err := s.storedKey(dir)
	return k.Kind, err
}

func (s Spec) ModelKey(dir *hoststate.Dir) func(context.Context, string) (gateway.Key, error) {
	return func(context.Context, string) (gateway.Key, error) {
		return s.storedKey(dir)
	}
}

func (s Spec) storedKey(dir *hoststate.Dir) (gateway.Key, error) {
	k, ok, err := dir.LoadKey(s.ID)
	if err != nil {
		return gateway.Key{}, err
	}
	kind := gateway.KeyKind(k.Kind)
	if _, known := s.KeyEnv[kind]; !ok || !known || kind == gateway.KeyChatGPT {
		return gateway.Key{}, ErrNoKey
	}
	return gateway.Key{Kind: kind, Value: k.Value}, nil
}
