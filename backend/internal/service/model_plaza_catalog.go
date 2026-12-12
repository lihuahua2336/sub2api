package service

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

func (s *GatewayService) plazaGroupModels(ctx context.Context, group *Group, configured []PlazaModel) ([]PlazaModel, error) {
	accounts, err := s.accountRepo.ListByGroup(ctx, group.ID)
	if err != nil || len(accounts) == 0 {
		return nil, err
	}

	platforms := []string{group.Platform}
	var routes []CompositeModelRoute
	if group.Platform == PlatformComposite {
		platforms = domain.CompositePrecedencePlatformIDs()
		if s.compositeResolver != nil && s.compositeResolver.repo != nil {
			routes, err = s.compositeResolver.repo.ListByGroup(ctx, group.ID, false)
			if err != nil {
				return nil, err
			}
		}
	}

	var models []PlazaModel
	for _, platform := range platforms {
		platformCtx := WithResolvedTargetPlatform(ctx, platform)
		ids, _ := availableModelsFromAccounts(accounts, platform)
		if ids == nil || hasPlazaModelPattern(ids) || platform == PlatformAnthropic && group.ModelAllowlistEnabled() {
			if !IsMultiProtocolAPIKeyProvider(platform) {
				ids = MergeModelIDs(ids, defaultModelsListCandidateIDs(platform))
			}
		}
		candidates := make(map[string]PlazaModel)
		add := func(id string) {
			id = strings.TrimSpace(id)
			name := strings.ToLower(id)
			if _, exists := candidates[name]; !exists {
				candidates[name] = PlazaModel{Name: id, Platform: platform}
			}
		}
		for _, id := range ids {
			add(id)
		}
		if group.ModelAllowlistEnabled() {
			for _, model := range group.ModelAllowlist.Models {
				add(model)
			}
		}
		for _, pricing := range group.ModelPricing {
			if pricing.Platform == "" || pricing.Platform == platform {
				for _, model := range pricing.Models {
					add(model)
				}
			}
		}
		for _, model := range configured {
			if model.Platform == platform {
				candidates[strings.ToLower(model.Name)] = model
			}
		}
		for _, route := range routes {
			if route.Enabled && route.MatchType == CompositeRouteMatchExact && route.TargetPlatform == platform {
				add(route.PublicModel)
				name := strings.ToLower(route.PublicModel)
				candidate := candidates[name]
				if candidate.upstreamModel == "" {
					candidate.upstreamModel = firstNonEmpty(route.UpstreamModel, route.PublicModel)
					candidates[name] = candidate
				}
			}
		}

		for _, candidate := range candidates {
			if candidate.Name == "" || strings.Contains(candidate.Name, "*") || !group.ModelAllowlist.Allows(candidate.Name) {
				continue
			}
			mapping := s.ResolveChannelMapping(platformCtx, group.ID, candidate.Name)
			if model := billingModelForRestriction(mapping.BillingModelSource, candidate.Name, mapping.MappedModel); model != "" && s.IsModelRestricted(platformCtx, group.ID, model) {
				continue
			}
			if s.plazaMatchAccount(platformCtx, group, accounts, mapping, &candidate) {
				models = append(models, candidate)
			}
		}
	}
	return models, nil
}

func hasPlazaModelPattern(ids []string) bool {
	for _, id := range ids {
		if strings.Contains(id, "*") {
			return true
		}
	}
	return false
}

func (s *GatewayService) plazaMatchAccount(ctx context.Context, group *Group, accounts []Account, mapping ChannelMappingResult, model *PlazaModel) bool {
	requested := mapping.MappedModel
	if model.upstreamModel != "" && !mapping.Mapped {
		requested = model.upstreamModel
	}
	var found, schedulingEnabled bool
	for i := range accounts {
		account := &accounts[i]
		if account.Platform != model.Platform &&
			(group.Platform == PlatformComposite || !mixedListingAccountAllowed(model.Platform, account) || !mixedListingModelAllowed(model.Platform, requested)) {
			continue
		}
		if !s.isModelSupportedByAccount(account, requested) {
			continue
		}
		upstream := requested
		if account.IsOpenAI() {
			upstream = resolveOpenAIAccountUpstreamModelForRequest(account, requested, false)
			if isRetiredOpenAISubscriptionModel(account, upstream) {
				continue
			}
		} else {
			upstream = firstNonEmpty(resolveAccountUpstreamModel(account, requested), requested)
		}
		if mapping.BillingModelSource == BillingModelSourceUpstream && s.IsModelRestricted(ctx, group.ID, upstream) {
			continue
		}
		if schedulingEnabled && !account.Schedulable {
			continue
		}
		if account.Schedulable && !schedulingEnabled {
			model.variableUpstream = false
		} else if found && model.upstreamModel != upstream {
			model.variableUpstream = true
		}
		found = true
		schedulingEnabled = account.Schedulable
		model.upstreamModel = upstream
	}
	model.SchedulingDisabled = found && !schedulingEnabled
	return found
}
