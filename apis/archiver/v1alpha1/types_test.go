/*
Copyright AppsCode Inc. and Contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	"testing"
	"time"
)

func TestParseCutoffTimeFromPeriod(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		period  string
		want    time.Time
		wantErr bool
	}{
		{period: "", want: now.AddDate(-1, 0, 0)}, // empty means DefaultLogRetentionPeriod
		{period: "8d", want: now.AddDate(0, 0, -8)},
		{period: "2w", want: now.AddDate(0, 0, -14)},
		{period: "3m", want: now.AddDate(0, -3, 0)},
		{period: "1y", want: now.AddDate(-1, 0, 0)},
		{period: "0d", wantErr: true},
		{period: "7mo", wantErr: true},
		{period: "12h", wantErr: true},
	}
	for _, c := range cases {
		got, err := ParseCutoffTimeFromPeriod(c.period, now)
		if c.wantErr {
			if err == nil {
				t.Errorf("period %q: expected an error, got %s", c.period, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("period %q: unexpected error: %v", c.period, err)
			continue
		}
		if !got.Equal(c.want) {
			t.Errorf("period %q: got %s, want %s", c.period, got, c.want)
		}
	}
}
