// Package protocol contains the schema-derived types and version constants for
// Artemis protocol v1. Hand-written protocol additions (the event decoder, ID
// validation, and fingerprint validation) belong here rather than under
// internal/.
//
// Files ending in _gen.go are generated from api/openapi.yaml and must not be
// edited by hand. Hand-written files in this package must not import anything
// under internal/.
package protocol
