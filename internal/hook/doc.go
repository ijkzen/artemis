// Package hook defines the OpenCode V2 plugin hook event schemas and the
// in-process registry that dispatches them.
//
// Every event type mirrors the TypeScript interfaces in OpenCode's
// packages/plugin/src/effect/{session,permission,shell,tool,aisdk}.ts and the
// shared schemas they reference. JSON property names, optionality, tagged
// unions, and payload shapes match OpenCode; comments only describe the
// mapping to Artemis where Go requires a different representation (for
// example a Go interface for a TypeScript union).
//
// The registry matches OpenCode's PluginHooks service: registrations run in
// registration order, model-scoped hooks may be limited to one provider, a
// disposed registration no longer runs, and only tool.execute.before may fail
// (with ToolError) to reject the call before the tool runs.
//
// Artemis extensions beyond OpenCode V2: SessionGenerate's Result short-circuit
// and session.stop (SessionStop), used for deterministic delivery gates.
package hook
