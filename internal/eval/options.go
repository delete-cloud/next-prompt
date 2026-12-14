package eval

import (
	"fmt"
	"math"
)

func ValidatePositiveDays(days float64) error {
	if math.IsNaN(days) || math.IsInf(days, 0) || days <= 0 {
		return fmt.Errorf("--days must be a finite positive number, got %v", days)
	}
	return nil
}

func ValidateNonNegativeInt(name string, v int) error {
	if v < 0 {
		return fmt.Errorf("--%s must be non-negative, got %d", name, v)
	}
	return nil
}
