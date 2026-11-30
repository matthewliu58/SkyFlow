package util

import (
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"os"
	"testing"
)

func priceLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// loadPriceModel loads the real bandwidth-price.json into the package global
// so tests exercise the shipped data, not a synthetic fixture.
func loadPriceModel(t *testing.T) {
	t.Helper()
	old := bandwidthModel
	t.Cleanup(func() { bandwidthModel = old })

	data, err := os.ReadFile("../bandwidth-price.json")
	if err != nil {
		t.Fatalf("read price file: %v", err)
	}
	var model BandwidthCostModel
	if err := json.Unmarshal(data, &model); err != nil {
		t.Fatalf("parse price file: %v", err)
	}
	bandwidthModel = &model
}

func wantPrice(t *testing.T, provider, src, dst string, want float64) {
	t.Helper()
	got, err := GetBandwidthPrice(provider, src, dst, priceLogger())
	if err != nil {
		t.Fatalf("%s %s->%s: unexpected error %v", provider, src, dst, err)
	}
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s %s->%s = %v, want %v", provider, src, dst, got, want)
	}
}

// Regression: runtime continent strings ("northAmerica" from config.yaml,
// "asia" from probe-targets.json) never matched the PascalCase JSON keys,
// so every GCP lookup silently fell back to Any->Any (0.15). Lookups must be
// case-insensitive and hit the real matrix.
func TestGetBandwidthPriceCaseInsensitive(t *testing.T) {
	loadPriceModel(t)
	wantPrice(t, "gcp", "northAmerica", "europe", 0.05)
	wantPrice(t, "gcp", "NorthAmerica", "Europe", 0.05)
	wantPrice(t, "gcp", "NORTHAMERICA", "EUROPE", 0.05)
	wantPrice(t, "gcp", "asia", "asia", 0.08)
	wantPrice(t, "gcp", "northAmerica", "asia", 0.08)
}

// The completed GCP matrix: previously missing rows (Oceania sources,
// SouthAmerica/Africa/MiddleEast same-continent) must not fall to 0.15.
func TestGetBandwidthPriceGCPMatrix(t *testing.T) {
	loadPriceModel(t)
	wantPrice(t, "gcp", "oceania", "europe", 0.10)
	wantPrice(t, "gcp", "oceania", "oceania", 0.10)
	wantPrice(t, "gcp", "southAmerica", "northAmerica", 0.14)
	wantPrice(t, "gcp", "southAmerica", "southAmerica", 0.14)
	wantPrice(t, "gcp", "africa", "africa", 0.11)
	wantPrice(t, "gcp", "middleEast", "middleEast", 0.11)
	// Any->dst fallback for an unknown source continent.
	wantPrice(t, "gcp", "antarctica", "southAmerica", 0.14)
	// Any->Any fallback for a fully unknown pair.
	wantPrice(t, "gcp", "antarctica", "atlantis", 0.15)
}

// Regression: the aws branch used to read only Any->Any (0.15), leaving the
// per-source keys dead. AWS/azure egress is source-based (~0.09 NA/EU).
func TestGetBandwidthPriceSourceBased(t *testing.T) {
	loadPriceModel(t)
	wantPrice(t, "aws", "northAmerica", "europe", 0.09)
	wantPrice(t, "aws", "asia", "northAmerica", 0.12)
	wantPrice(t, "aws", "oceania", "asia", 0.12)
	wantPrice(t, "aws", "antarctica", "europe", 0.09) // Any->Any default
	wantPrice(t, "azure", "europe", "asia", 0.087)
	wantPrice(t, "azure", "asia", "europe", 0.12)
	wantPrice(t, "vultr", "northAmerica", "asia", 0.01)
	wantPrice(t, "digitalocean", "europe", "asia", 0.01)
}

func TestGetBandwidthPriceUnknownProvider(t *testing.T) {
	loadPriceModel(t)
	if _, err := GetBandwidthPrice("onprem", "asia", "europe", priceLogger()); err == nil {
		t.Fatal("unsupported provider must return an error")
	}
	if _, err := GetBandwidthPrice("hetzner", "asia", "europe", priceLogger()); err == nil {
		t.Fatal("unknown provider must return an error")
	}
}
