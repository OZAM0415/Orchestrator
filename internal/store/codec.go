package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// snapshotImage keeps the decoded state together with the exact published bytes.
// Once acquired, its model and byte slices are treated as immutable.
type snapshotImage struct {
	snapshot *snapshot
	wire     []byte
	body     []byte
	checksum string
}

func encodeSnapshot(s snapshot) ([]byte, error) {
	image, err := encodeSnapshotImage(s)
	return image.wire, err
}

func encodeSnapshotImage(s snapshot) (snapshotImage, error) {
	if err := s.validate(); err != nil {
		return snapshotImage{}, failure(kindInvalidSnapshot, "validate snapshot before encoding: "+err.Error(), err)
	}
	dto, err := toDTO(s)
	if err != nil {
		return snapshotImage{}, codecFailure("prepare snapshot fields", err)
	}
	if err := validateDTOText(reflect.ValueOf(dto), "snapshot"); err != nil {
		return snapshotImage{}, codecFailure("encode snapshot", err)
	}
	body, err := json.Marshal(dto)
	if err != nil {
		return snapshotImage{}, failure(kindInvalidFormat, "encode snapshot body", err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	// Embed exactly the bytes that were hashed. Marshaling a RawMessage in
	// another object can compact whitespace and alter escapes.
	wire := make([]byte, 0, len(body)+90)
	wire = append(wire, `{"snapshot":`...)
	wire = append(wire, body...)
	wire = fmt.Appendf(wire, `,"sha256":"%s"}`, digest)
	return snapshotImage{snapshot: &s, wire: wire, body: body, checksum: digest}, nil
}

func decodeSnapshot(wire []byte) (snapshot, error) {
	image, err := decodeSnapshotImage(wire)
	if err != nil {
		return snapshot{}, err
	}
	return *image.snapshot, nil
}

func decodeSnapshotImage(wire []byte) (snapshotImage, error) {
	if err := validateJSONLexically(wire); err != nil {
		return snapshotImage{}, failure(kindInvalidFormat, "validate snapshot JSON", err)
	}
	envelope, err := readJSONObject(bytes.TrimSpace(wire), "file")
	if err != nil {
		return snapshotImage{}, codecFailure("decode snapshot envelope", err)
	}
	body, hasBody := envelope["snapshot"]
	digestRaw, hasDigest := envelope["sha256"]
	if len(envelope) != 2 || !hasBody || !hasDigest {
		return snapshotImage{}, failure(kindInvalidFormat, "snapshot envelope requires exactly snapshot and sha256", nil)
	}
	// RawMessage is the exact object value, without the enclosing object's whitespace.
	if len(body) == 0 || body[0] != '{' {
		return snapshotImage{}, failure(kindInvalidFormat, "snapshot must be an object", nil)
	}
	var storedDigest string
	if len(digestRaw) == 0 || digestRaw[0] != '"' || json.Unmarshal(digestRaw, &storedDigest) != nil || !lowerHex(storedDigest, sha256.Size*2) {
		return snapshotImage{}, failure(kindInvalidFormat, "sha256 must be a lower-case hexadecimal digest", nil)
	}
	if computed := fmt.Sprintf("%x", sha256.Sum256(body)); storedDigest != computed {
		return snapshotImage{}, failure(kindChecksumMismatch, "verify snapshot checksum", nil)
	}

	s, err := decodeSnapshotBody(body)
	if err != nil {
		return snapshotImage{}, err
	}
	return snapshotImage{snapshot: &s, wire: bytes.Clone(wire), body: body, checksum: storedDigest}, nil
}

func decodeSnapshotBody(body []byte) (snapshot, error) {
	fields, err := readJSONObject(body, "snapshot")
	if err != nil {
		return snapshot{}, codecFailure("decode snapshot version", err)
	}
	versionRaw, found := fields["SchemaVersion"]
	if !found {
		return snapshot{}, failure(kindInvalidFormat, "snapshot.SchemaVersion is required", nil)
	}
	if err := validateDTOValue(versionRaw, reflect.TypeFor[uint32](), "snapshot.SchemaVersion", false); err != nil {
		return snapshot{}, codecFailure("decode schema version", err)
	}
	var version uint32
	if err := json.Unmarshal(versionRaw, &version); err != nil {
		return snapshot{}, failure(kindInvalidFormat, "decode schema version", err)
	}
	if version != snapshotSchemaVersion {
		return snapshot{}, failure(kindUnsupportedSchema, "check snapshot schema version", nil)
	}

	var dto snapshotDTO
	if err := validateDTOObject(fields, reflect.TypeFor[snapshotDTO](), "snapshot"); err != nil {
		return snapshot{}, codecFailure("decode snapshot fields", err)
	}
	if err := json.Unmarshal(body, &dto); err != nil {
		return snapshot{}, failure(kindInvalidFormat, "decode snapshot values", err)
	}
	s, err := fromDTO(dto)
	if err != nil {
		return snapshot{}, codecFailure("restore snapshot values", err)
	}
	if err := s.validate(); err != nil {
		return snapshot{}, failure(kindInvalidSnapshot, "validate restored snapshot: "+err.Error(), err)
	}
	return s, nil
}

func codecFailure(operation string, cause error) error {
	var field *jsonFieldError
	if errors.As(cause, &field) {
		operation = operation + " at " + field.path + ": " + field.problem
	}
	var dto *dtoValueError
	if errors.As(cause, &dto) {
		operation = operation + " at " + dto.field + ": " + dto.detail
	}
	return failure(kindInvalidFormat, operation, cause)
}
