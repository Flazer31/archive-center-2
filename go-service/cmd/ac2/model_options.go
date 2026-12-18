package main

import "archivecenter2/goservice/internal/provider"

func tierSupport() map[string]string {
	support := make(map[string]string, len(provider.Providers)+2)
	for _, p := range provider.Providers {
		support[p.ID] = provider.ServiceTierSupport(p.ID)
	}
	support["openai-compat"] = provider.ServiceTierSupport("openai-compat")
	support[provider.HostProviderID] = provider.ServiceTierSupport(provider.HostProviderID)
	return support
}

func tierProviders() []string {
	var ids []string
	for _, p := range provider.Providers {
		if provider.SupportsServiceTier(p.ID) {
			ids = append(ids, p.ID)
		}
	}
	return ids
}
