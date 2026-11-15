package main

import (
	"gopkg.in/yaml.v2"

	"github.com/polarisagi/polaris/configs"
	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

func builtinMarketplacePolicies() ([]protocol.Marketplace, error) {
	data, err := configs.FS.ReadFile("extensions/marketplaces.yaml")
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "polaris: trusted marketplace policies unavailable", err)
	}
	var rows []protocol.Marketplace
	if err := yaml.Unmarshal(data, &rows); err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalidInput, "polaris: trusted marketplace policies invalid", err)
	}
	return rows, nil
}
