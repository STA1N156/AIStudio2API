package config

// ModelQuotaWeights applies only to cooldown display and forecasts. Free is always 1.
type ModelQuotaWeights struct {
	Pro   float64 `json:"pro"`
	Ultra float64 `json:"ultra"`
}

func (weights ModelQuotaWeights) Valid() bool {
	const maxWeight = 1_000_000
	return weights.Pro > 0 && weights.Pro <= maxWeight && weights.Ultra > 0 && weights.Ultra <= maxWeight
}
