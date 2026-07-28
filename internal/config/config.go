// Package config owns the service's small, persistent YAML configuration.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultRate   = "+0%"
	DefaultVolume = "+0%"
	DefaultPitch  = "+0Hz"
)

var (
	percentPattern = regexp.MustCompile(`^[+-]\d+%$`)
	pitchPattern   = regexp.MustCompile(`^[+-]\d+Hz$`)
)

// Config is persisted as YAML. Voice intentionally has no default: Edge TTS
// requests must fail until an operator selects one.
type Config struct {
	Voice  string `yaml:"voice" json:"voice"`
	Rate   string `yaml:"rate" json:"rate"`
	Volume string `yaml:"volume" json:"volume"`
	Pitch  string `yaml:"pitch" json:"pitch"`
}

// Store keeps the active configuration and its backing file. The service is
// intended for a single trusted operator, so updates deliberately do not
// coordinate concurrent writers.
type Store struct {
	path   string
	config Config
}

func Load(path string) (*Store, error) {
	store := &Store{path: path}

	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read config: %w", err)
	}
	if err == nil && len(data) > 0 {
		if err := yaml.Unmarshal(data, &store.config); err != nil {
			return nil, fmt.Errorf("parse config YAML: %w", err)
		}
	}

	// Empty rate, volume, and pitch are treated as omitted fields. This gives
	// old or minimal configuration files the documented defaults on startup.
	store.applyDefaults()
	if err := store.persist(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *Store) Get() Config { return s.config }

func (s *Store) Update(next Config) (Config, error) {
	next.Voice = strings.TrimSpace(next.Voice)
	next.Rate = strings.TrimSpace(next.Rate)
	next.Volume = strings.TrimSpace(next.Volume)
	next.Pitch = strings.TrimSpace(next.Pitch)
	next.applyDefaults()
	if err := ValidateProsody(next); err != nil {
		return Config{}, err
	}

	s.config = next
	if err := s.persist(); err != nil {
		return Config{}, err
	}
	return s.config, nil
}

func (s *Store) applyDefaults() {
	if s.config.Rate == "" {
		s.config.Rate = DefaultRate
	}
	if s.config.Volume == "" {
		s.config.Volume = DefaultVolume
	}
	if s.config.Pitch == "" {
		s.config.Pitch = DefaultPitch
	}
}

func (c *Config) applyDefaults() {
	if c.Rate == "" {
		c.Rate = DefaultRate
	}
	if c.Volume == "" {
		c.Volume = DefaultVolume
	}
	if c.Pitch == "" {
		c.Pitch = DefaultPitch
	}
}

func ValidateProsody(c Config) error {
	if !percentPattern.MatchString(c.Rate) {
		return fmt.Errorf("rate must use the signed percent form, for example +0%%")
	}
	if !percentPattern.MatchString(c.Volume) {
		return fmt.Errorf("volume must use the signed percent form, for example +0%%")
	}
	if !pitchPattern.MatchString(c.Pitch) {
		return fmt.Errorf("pitch must use the signed Hz form, for example +0Hz")
	}
	return nil
}

func (s *Store) persist() error {
	data, err := yaml.Marshal(s.config)
	if err != nil {
		return fmt.Errorf("marshal config YAML: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	if err := os.WriteFile(s.path, data, 0o600); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return nil
}
