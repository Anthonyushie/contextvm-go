package core

import (
	"reflect"
	"testing"
	"time"
)

func TestNewMessageTemplate(t *testing.T) {
	tests := []struct {
		name      string
		extraTags [][]string
		want      [][]string
	}{
		{name: "no extra tags", want: [][]string{{"p", "abc"}}},
		{
			name:      "extra tags follow the p tag",
			extraTags: [][]string{{"e", "123"}, {"support_encryption"}},
			want:      [][]string{{"p", "abc"}, {"e", "123"}, {"support_encryption"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := time.Now().Unix()
			got := NewMessageTemplate("abc", "hello", tt.extraTags...)
			after := time.Now().Unix()

			if got.Kind != 25910 {
				t.Errorf("Kind = %d, want 25910", got.Kind)
			}
			if got.Content != "hello" {
				t.Errorf("Content = %q, want %q", got.Content, "hello")
			}
			if got.CreatedAt < before || got.CreatedAt > after {
				t.Errorf("CreatedAt = %d, want between %d and %d", got.CreatedAt, before, after)
			}
			if !reflect.DeepEqual(got.Tags, tt.want) {
				t.Errorf("Tags = %v, want %v", got.Tags, tt.want)
			}
		})
	}
}
