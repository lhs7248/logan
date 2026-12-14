package config

import (
	"testing"
	"time"
)

func TestSplitRetentionConfiguration(t *testing.T) {
	values := map[string]string{"LOGAN_RETENTION": "720h", "LOGAN_DETAIL_RETENTION": "360h"}
	c, err := Load(func(k string) string { return values[k] })
	if err != nil || c.Maintenance.Retention != 30*24*time.Hour || c.Maintenance.DetailRetention != 15*24*time.Hour {
		t.Fatalf("split retention not loaded: %+v, %v", c.Maintenance, err)
	}
	for _, value := range []string{"0h", "721h", "bad"} {
		values["LOGAN_DETAIL_RETENTION"] = value
		if _, err := Load(func(k string) string { return values[k] }); err == nil {
			t.Fatalf("accepted invalid details retention %q", value)
		}
	}
}

func TestSplitRetentionRequiresEnabledNativeReparse(t *testing.T) {
	c := Config{Native: Native{Enabled: true, Timeout: time.Second}, Database: Database{Enabled: true}, OSS: OSS{Timeout: time.Second}}
	values := map[string]string{"LOGAN_MAINTENANCE_ENABLED": "true", "LOGAN_RETENTION": "720h", "LOGAN_DETAIL_RETENTION": "360h"}
	if err := loadMaintenance(&c, func(k string) string { return values[k] }); err == nil {
		t.Fatal("enabled detail cleanup without native reparse")
	}
	c.NativeQuery.Enabled = true
	if err := loadMaintenance(&c, func(k string) string { return values[k] }); err != nil {
		t.Fatal(err)
	}
}
