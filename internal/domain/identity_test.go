package domain_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestIDValidity(t *testing.T) {
	// INV-01 requires each identifier to be a nonempty value.
	tests := []struct {
		name  string
		value string
		valid bool
	}{
		{name: "nonempty", value: "opaque-id", valid: true},
		{name: "empty", value: "", valid: false},
		{name: "whitespace only", value: " \t\u2003", valid: true},
		{name: "surrounding whitespace", value: " opaque-id ", valid: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results := []struct {
				name  string
				valid bool
			}{
				{name: "JobID", valid: domain.JobID(tt.value).IsValid()},
				{name: "AttemptID", valid: domain.AttemptID(tt.value).IsValid()},
				{name: "EventID", valid: domain.EventID(tt.value).IsValid()},
				{name: "AgentInstanceID", valid: domain.AgentInstanceID(tt.value).IsValid()},
			}
			for _, result := range results {
				if result.valid != tt.valid {
					t.Errorf("%s(%q).IsValid() = %t, want %t", result.name, tt.value, result.valid, tt.valid)
				}
			}
		})
	}
}

func TestInitialGeneration(t *testing.T) {
	// INV-03 starts the first attempt at generation 1.
	if domain.InitialGeneration != 1 {
		t.Errorf("InitialGeneration = %d, want 1", domain.InitialGeneration)
	}
	if got, want := reflect.TypeOf(domain.InitialGeneration), reflect.TypeOf(domain.Generation(0)); got != want {
		t.Errorf("InitialGeneration type = %v, want %v", got, want)
	}
}

func TestGenerationValidity(t *testing.T) {
	var zero domain.Generation
	tests := []struct {
		name       string
		generation domain.Generation
		valid      bool
	}{
		{name: "zero value", generation: zero, valid: false},
		{name: "negative", generation: -1, valid: false},
		{name: "minimum int64", generation: math.MinInt64, valid: false},
		{name: "initial", generation: domain.InitialGeneration, valid: true},
		{name: "later", generation: 2, valid: true},
		{name: "maximum int64", generation: math.MaxInt64, valid: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.generation.IsValid(); got != tt.valid {
				t.Errorf("Generation(%d).IsValid() = %t, want %t", tt.generation, got, tt.valid)
			}
		})
	}
}

func TestDomainTypeDefinitions(t *testing.T) {
	tests := []struct {
		name       string
		actualType reflect.Type
		kind       reflect.Kind
	}{
		{name: "JobID", actualType: reflect.TypeOf(domain.JobID("")), kind: reflect.String},
		{name: "AttemptID", actualType: reflect.TypeOf(domain.AttemptID("")), kind: reflect.String},
		{name: "EventID", actualType: reflect.TypeOf(domain.EventID("")), kind: reflect.String},
		{name: "AgentInstanceID", actualType: reflect.TypeOf(domain.AgentInstanceID("")), kind: reflect.String},
		{name: "Generation", actualType: reflect.TypeOf(domain.Generation(0)), kind: reflect.Int64},
		{name: "JobStatus", actualType: reflect.TypeOf(domain.JobStatus("")), kind: reflect.String},
		{name: "AttemptStatus", actualType: reflect.TypeOf(domain.AttemptStatus("")), kind: reflect.String},
	}

	const packagePath = "github.com/OZAM0415/Orchestrator/internal/domain"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.actualType.Name() != tt.name || tt.actualType.PkgPath() != packagePath || tt.actualType.Kind() != tt.kind {
				t.Errorf("type = %v (package %q, kind %v), want %s.%s with kind %v", tt.actualType, tt.actualType.PkgPath(), tt.actualType.Kind(), packagePath, tt.name, tt.kind)
			}
		})
	}
}
