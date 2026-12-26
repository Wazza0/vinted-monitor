package config

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
)

func validConfig() *Config {
	cfg := &Config{Watches: []WatchConfig{{Name: "w", Market: "uk"}}}
	cfg.ApplyDefaults()
	return cfg
}

func TestMuteNormalize(t *testing.T) {
	got := MuteConfig{
		Sellers:  []string{" @SpamShop ", "spamshop", "", "@", "other"},
		Keywords: []string{"Fake", " fake ", "Kids  "},
	}.Normalize()

	if want := []string{"other", "spamshop"}; !slices.Equal(slices.Sorted(slices.Values(got.Sellers)), want) {
		t.Errorf("sellers = %q, want %q in any order", got.Sellers, want)
	}
	if want := []string{"fake", "kids"}; !slices.Equal(slices.Sorted(slices.Values(got.Keywords)), want) {
		t.Errorf("keywords = %q, want %q in any order", got.Keywords, want)
	}
}

func TestMuteValidate(t *testing.T) {
	tests := []struct {
		name    string
		mute    MuteConfig
		wantErr string
	}{
		{"empty", MuteConfig{}, ""},
		{"ordinary", MuteConfig{Sellers: []string{"a"}, Keywords: []string{"kids"}}, ""},
		{"two-rune keyword", MuteConfig{Keywords: []string{"éé"}}, ""},
		{"one-letter keyword would hide everything", MuteConfig{Keywords: []string{"a"}}, "at least 2 characters"},
		{"too many", MuteConfig{Sellers: make([]string, MaxMuteEntries+1)}, "at most"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			cfg.Mute = tt.mute
			err := cfg.Validate()
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestMuteOmittedFromJSONWhenEmpty(t *testing.T) {
	data, err := json.Marshal(validConfig())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"mute"`) {
		t.Fatalf("empty mute list should not be written to config files: %s", data)
	}
}

func TestResalePriceValidateAndClone(t *testing.T) {
	for _, bad := range []float64{-1, math.NaN(), math.Inf(1)} {
		cfg := validConfig()
		cfg.Watches[0].ResalePrice = &bad
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "resale_price") {
			t.Errorf("resale_price %v: Validate() = %v, want a resale_price error", bad, err)
		}
	}

	cfg := validConfig()
	price := 60.0
	cfg.Watches[0].ResalePrice = &price
	cfg.Mute = MuteConfig{Sellers: []string{"a"}, Keywords: []string{"kids"}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}

	cp := cfg.Clone()
	*cp.Watches[0].ResalePrice = 1
	cp.Mute.Sellers[0], cp.Mute.Keywords[0] = "changed", "changed"
	if *cfg.Watches[0].ResalePrice != 60 || cfg.Mute.Sellers[0] != "a" || cfg.Mute.Keywords[0] != "kids" {
		t.Fatalf("Clone shares memory with the original: %+v", cfg)
	}
}

func TestExampleConfigLoads(t *testing.T) {
	cfg, err := Load("../../config.example.json")
	if err != nil {
		t.Fatalf("config.example.json: %v", err)
	}
	if len(cfg.Mute.Sellers)+len(cfg.Mute.Keywords) != 0 {
		t.Error("the example config should not hide anything")
	}
}
