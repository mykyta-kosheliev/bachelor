package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type CPUQuantity string

func (quantity *CPUQuantity) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("resources.cpu must be a scalar such as 0.5 or \"500m\"")
	}

	*quantity = CPUQuantity(strings.TrimSpace(node.Value))

	return nil
}

func (quantity *CPUQuantity) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)

	if len(data) > 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}

		*quantity = CPUQuantity(strings.TrimSpace(text))

		return nil
	}

	if string(data) == "null" {
		*quantity = ""

		return nil
	}

	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return fmt.Errorf("resources.cpu: %w", err)
	}

	*quantity = CPUQuantity(number.String())

	return nil
}

func (quantity CPUQuantity) Millicores() (int64, error) {
	text := strings.TrimSpace(string(quantity))
	if text == "" {
		return 0, nil
	}

	if millis, isMillicores := strings.CutSuffix(text, "m"); isMillicores {
		value, err := strconv.ParseInt(millis, 10, 64)
		if err != nil || value < 0 {
			return 0, fmt.Errorf("invalid cpu quantity %q", text)
		}

		return value, nil
	}

	cores, err := strconv.ParseFloat(text, 64)
	if err != nil || cores < 0 || math.IsInf(cores, 0) || math.IsNaN(cores) {
		return 0, fmt.Errorf("invalid cpu quantity %q", text)
	}

	return int64(math.Round(cores * 1000)), nil
}
