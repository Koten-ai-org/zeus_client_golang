// SPDX-License-Identifier: BUSL-1.1

// Package api is the typed facade: Agent, Zeus (data verbs), Catalog, Debug, Session, Observer.
//
// Observer is the Client crawl registry (On / OnAny before Agent.RunTurn).
// It is not a journal stream. Changing arguments or the tool body stays on middleware.
//
// ZCG-11 lands stub ZeusAPI / AgentAPI handles that hold the Client. ZCG-15
// lands CatalogAPI (mock load, extract stamp, public mini_schema). ZCG-13
// fills ZeusAPI Call / Search / Find / Get / Project + SearchSuggest. ZCG-19
// fills SessionAPI Create / Continue / Rehydrate. ZCG-16 fills SessionAPI.Trace.
// ZCG-24 fills AgentAPI.RunTurn; ZCG-25 defaults the agent chain to SecurityHooks.
// ZCG-27 fills DebugAPI (export_journal / spans).
// ZCG-31 fills UnitsAPI (AgentTurn / ZeusDirect).
// ZCG-39 fills JobsAPI (Run / Watch / Get / Cancel); missing host → 130001.
package api
