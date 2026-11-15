package marketplace

import (
	"context"
	"strings"

	"github.com/polarisagi/polaris/internal/protocol"
	"github.com/polarisagi/polaris/pkg/apperr"
)

const ComponentPolicySkillsOnly = "skills_only"
const KnowledgeWorkPluginsMarketplaceID = "anthropic/knowledge-work-plugins"
const knowledgeWorkPluginsRepoURL = "https://github.com/anthropics/knowledge-work-plugins"

// WithTrustedMarketplaces 接收嵌入式内置配置；DB中的来源地址必须与该配置完全相同。
func (s *CatalogSync) WithTrustedMarketplaces(rows []protocol.Marketplace) error {
	s.trusted = make(map[string]protocol.Marketplace, len(rows))
	for _, row := range rows {
		if row.ComponentPolicy == "" && len(row.CatalogAliases) == 0 {
			continue
		}
		if row.ID != KnowledgeWorkPluginsMarketplaceID || row.Type != "plugin" || row.RepoURL != knowledgeWorkPluginsRepoURL || row.ComponentPolicy != ComponentPolicySkillsOnly {
			return apperr.New(apperr.CodeInvalidInput, "marketplace: invalid trusted skill-only source policy for "+row.ID)
		}
		if err := validateCatalogAliases(row); err != nil {
			return err
		}
		s.trusted[row.ID] = row
	}
	if _, ok := s.trusted[KnowledgeWorkPluginsMarketplaceID]; !ok {
		return apperr.New(apperr.CodeInvalidInput, "marketplace: required knowledge-work skills-only source policy is missing")
	}
	return nil
}

func (s *CatalogSync) trustedMarketplace(ctx context.Context, id string) (protocol.Marketplace, error) {
	configured, ok := s.trusted[id]
	if !ok || configured.ComponentPolicy == "" {
		return protocol.Marketplace{}, apperr.New(apperr.CodeNotFound, "marketplace: no trusted install policy for "+id)
	}
	if s.extRepo == nil {
		return protocol.Marketplace{}, apperr.New(apperr.CodeServiceUnavailable, "marketplace: installation repository unavailable")
	}
	current, err := s.extRepo.GetMarketplace(ctx, id)
	if err != nil {
		return protocol.Marketplace{}, apperr.Wrap(apperr.CodeOf(err), "marketplace: load trusted source", err)
	}
	if current == nil || current.RepoURL != configured.RepoURL || current.Type != configured.Type {
		return protocol.Marketplace{}, apperr.New(apperr.CodeForbidden, "marketplace: trusted source URL mismatch for "+id)
	}
	return configured, nil
}

func (s *CatalogSync) legacyCatalogTarget(id string) (protocol.Marketplace, string, bool) {
	for _, source := range s.trusted {
		if target, ok := source.CatalogAliases[id]; ok {
			return source, target, true
		}
	}
	return protocol.Marketplace{}, "", false
}

func (s *CatalogSync) LegacyCatalogAliases() map[string]string {
	aliases := map[string]string{}
	for _, source := range s.trusted {
		for oldID, targetID := range source.CatalogAliases {
			aliases[oldID] = targetID
		}
	}
	return aliases
}

func (s *CatalogSync) isAliasFor(source protocol.Marketplace, id string) bool {
	for oldID, target := range source.CatalogAliases {
		if oldID == id || target == id {
			return true
		}
	}
	return false
}

// trustedEntryPolicy 判断指定条目是否受 skills-only 策略管辖。
// Skills-only is scoped to exact package targets represented by retired-source
// aliases. Other entries in the marketplace retain their declared full behavior.
func trustedEntryPolicy(source protocol.Marketplace, entryID string) bool {
	if source.ComponentPolicy != ComponentPolicySkillsOnly {
		return false
	}
	for _, target := range source.CatalogAliases {
		if target == entryID {
			return true
		}
	}
	return false
}

func canonicalCatalogID(source protocol.Marketplace, id string) string {
	if target, ok := source.CatalogAliases[id]; ok {
		return target
	}
	for _, target := range source.CatalogAliases {
		if target == id {
			return id
		}
	}
	return id
}

func skillNamespaceFromLegacyID(id string) string {
	name := id[strings.LastIndex(id, "/")+1:]
	return strings.TrimSpace(name)
}
