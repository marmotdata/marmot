package nifi

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProcessorPropertiesAreSentWithoutSecrets(t *testing.T) {
	address, broken, parameter, words := "https://u:p4ss@h.example.com:8443/x?t=p4ss", "http://u:p4 ss@h", "http://#{api.host}:#{port}/x?key=p4ss", "#{topic}"
	assert.Equal(t, map[string]any{
		"HTTP URL": "https://h.example.com:8443/x", "Broken": maskedValue, "Parameter": "http://#{api.host}:#{port}/x", "Topic": "#{topic}",
	}, publicProperties(processorConfig{Properties: map[string]*string{"HTTP URL": &address, "Broken": &broken, "Parameter": &parameter, "Topic": &words}}))
}
