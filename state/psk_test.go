package state

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPresharedKeyRoundTripsThroughCentralConfig(t *testing.T) {
	key := GeneratePresharedKey()
	text, err := key.MarshalText()
	require.NoError(t, err)

	var cfg CentralCfg
	require.NoError(t, yaml.Unmarshal([]byte("preshared_key: "+string(text)+"\n"), &cfg))
	require.NotNil(t, cfg.PresharedKey)
	assert.Equal(t, key, *cfg.PresharedKey)

	err, clone := cfg.Clone()
	require.NoError(t, err)
	assert.Equal(t, key, *clone.PresharedKey)
}

func TestPresharedKeyIsOmittedWhenUnset(t *testing.T) {
	data, err := yaml.Marshal(CentralCfg{})
	require.NoError(t, err)
	assert.NotContains(t, string(data), "preshared_key")
}

func TestPresharedKeyErrorsDoNotEchoTheKey(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("a secret that is too short"))
	for _, value := range []string{short, "not base64 " + short} {
		var cfg CentralCfg
		err := yaml.Unmarshal([]byte("preshared_key: "+value+"\n"), &cfg)
		require.Error(t, err)
		assert.False(t, strings.Contains(err.Error(), short), "error leaks the key: %v", err)
	}
}

func TestCentralConfigValidatorRejectsZeroPresharedKey(t *testing.T) {
	cfg := CentralCfg{PresharedKey: &NyPresharedKey{}}
	assert.ErrorContains(t, CentralConfigValidator(&cfg), "preshared_key")

	key := GeneratePresharedKey()
	cfg.PresharedKey = &key
	assert.NoError(t, CentralConfigValidator(&cfg))
}
