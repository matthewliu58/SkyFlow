package util

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// Global model variable
var bandwidthModel *BandwidthCostModel

const (
	bandwidthPricing = "bandwidth-price.json"
)

type BandwidthCostModel struct {
	Unit       string                        `json:"unit"`
	Dimension  string                        `json:"dimension"`
	Continents []string                      `json:"continents"`
	Providers  map[string]map[string]float64 `json:"providers"`
}

// LoadBandwidthCost initializes global bandwidthModel and logs
func LoadBandwidthCost(logger *slog.Logger) error {
	exePath, err := os.Executable()
	if err != nil {
		logger.Error("failed to get executable path", "err", err)
		return fmt.Errorf("failed to get executable path: %w", err)
	}

	exeDir := filepath.Dir(exePath)
	costFile := filepath.Join(exeDir, bandwidthPricing)
	logger.Info("loading bandwidth price file", "file", costFile)

	data, err := os.ReadFile(costFile)
	if err != nil {
		logger.Error("failed to read bandwidth cost file", "err", err)
		return fmt.Errorf("failed to read bandwidth cost file: %w", err)
	}

	var model BandwidthCostModel
	if err := json.Unmarshal(data, &model); err != nil {
		logger.Error("failed to parse bandwidth cost JSON", "err", err)
		return fmt.Errorf("failed to parse bandwidth cost JSON: %w", err)
	}

	bandwidthModel = &model
	b, _ := json.Marshal(model)
	logger.Info("bandwidth price model loaded successfully", "providers", b)

	return nil
}

// continentCanonical maps any case variant of a continent name to the
// PascalCase form used as JSON keys. Runtime inputs are inconsistent: config
// uses "northAmerica", probe targets use "asia"; exact-match lookups used to
// miss every GCP key and silently fall back to the Any->Any price.
var continentCanonical = map[string]string{
	"northamerica": "NorthAmerica",
	"europe":       "Europe",
	"asia":         "Asia",
	"oceania":      "Oceania",
	"southamerica": "SouthAmerica",
	"africa":       "Africa",
	"middleeast":   "MiddleEast",
}

func normalizeContinent(c string) string {
	if v, ok := continentCanonical[strings.ToLower(c)]; ok {
		return v
	}
	return c
}

// GetBandwidthPrice uses global bandwidthModel and logs
func GetBandwidthPrice(provider, srcContinent, dstContinent string, logger *slog.Logger) (float64, error) {
	if bandwidthModel == nil {
		logger.Info("bandwidthModel not initialized, loading now")
		if err := LoadBandwidthCost(logger); err != nil {
			return 0, err
		}
	}

	srcContinent = normalizeContinent(srcContinent)
	dstContinent = normalizeContinent(dstContinent)

	if providerMap, ok := bandwidthModel.Providers[provider]; ok {
		var price float64
		var found bool

		switch provider {
		case "gcp":
			// Destination-sensitive matrix: exact pair, then Any->dst, then Any->Any.
			key := fmt.Sprintf("%s->%s", srcContinent, dstContinent)
			price, found = providerMap[key]
			if !found {
				key = fmt.Sprintf("Any->%s", dstContinent)
				price, found = providerMap[key]
				if !found {
					price, found = providerMap["Any->Any"]
				}
			}
		case "aws", "azure", "vultr", "digitalocean":
			// Source-based egress pricing: src->Any, then Any->Any.
			key := fmt.Sprintf("%s->Any", srcContinent)
			price, found = providerMap[key]
			if !found {
				price, found = providerMap["Any->Any"]
			}
		default:
			logger.Error("unsupported provider", "provider", provider)
			return 0, fmt.Errorf("unsupported provider: %s", provider)
		}

		if !found {
			logger.Error("no matching price found", "provider", provider, "src", srcContinent, "dst", dstContinent)
			// Return a high price as fallback
			return 0.2, fmt.Errorf("no matching price found: %s %s->%s", provider, srcContinent, dstContinent)
		}

		logger.Info("bandwidth price retrieved", "provider", provider, "src", srcContinent, "dst", dstContinent, "price", price)
		return price, nil
	}

	logger.Error("provider does not exist", "provider", provider)
	return 0.2, fmt.Errorf("provider does not exist: %s", provider)
}
