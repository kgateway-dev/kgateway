package helmutils

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnmarshalValuesFile(t *testing.T) {
	tests := []struct {
		name    string
		values  string
		want    map[string]any
		wantErr bool
	}{
		{
			name:   "nested values",
			values: "controller:\n  enabled: true\n  replicas: 2\n  args: [--debug]\n",
			want: map[string]any{
				"controller": map[string]any{
					"enabled":  true,
					"replicas": float64(2),
					"args":     []any{"--debug"},
				},
			},
		},
		{name: "empty file", want: map[string]any{}},
		{name: "empty mapping", values: "{}", want: map[string]any{}},
		{name: "malformed YAML", values: "args: [", wantErr: true},
		{name: "top-level sequence", values: "- item", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "values.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tt.values), 0o600))

			got, err := UnmarshalValuesFile(path)
			if tt.wantErr {
				require.Error(t, err)
				require.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}

	t.Run("missing file", func(t *testing.T) {
		got, err := UnmarshalValuesFile(filepath.Join(t.TempDir(), "missing.yaml"))
		require.ErrorIs(t, err, fs.ErrNotExist)
		require.Nil(t, got)
	})
}

func TestMergeMaps(t *testing.T) {
	tests := []struct {
		name                  string
		base, overrides, want map[string]any
	}{
		{name: "nil inputs", want: map[string]any{}},
		{
			name:      "merge nested values and preserve siblings",
			base:      map[string]any{"image": map[string]any{"repository": "kgateway", "tag": "old"}},
			overrides: map[string]any{"image": map[string]any{"tag": "new"}, "enabled": true},
			want:      map[string]any{"image": map[string]any{"repository": "kgateway", "tag": "new"}, "enabled": true},
		},
		{
			name:      "map replaces scalar",
			base:      map[string]any{"service": false},
			overrides: map[string]any{"service": map[string]any{"port": 80}},
			want:      map[string]any{"service": map[string]any{"port": 80}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, MergeMaps(tt.base, tt.overrides))
		})
	}
}
