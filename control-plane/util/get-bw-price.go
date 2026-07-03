package util

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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

// GetBandwidthPrice uses global bandwidthModel and logs
func GetBandwidthPrice(provider, srcContinent, dstContinent string, logger *slog.Logger) (float64, error) {
	if bandwidthModel == nil {
		logger.Info("bandwidthModel not initialized, loading now")
		if err := LoadBandwidthCost(logger); err != nil {
			return 0, err
		}
	}

	if providerMap, ok := bandwidthModel.Providers[provider]; ok {
		var price float64
		var found bool

		switch provider {
		case "gcp":
			key := fmt.Sprintf("%s->%s", srcContinent, dstContinent)
			price, found = providerMap[key]
			if !found {
				key = fmt.Sprintf("Any->%s", dstContinent)
				price, found = providerMap[key]
				if !found {
					price, found = providerMap["Any->Any"]
				}
			}
		case "aws", "digitalocean":
			price, found = providerMap["Any->Any"]
		case "azure":
			if srcContinent == dstContinent {
				price, found = providerMap["SameContinent"]
			} else {
				price, found = providerMap["DifferentContinent"]
			}
		case "vultr":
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
