package eval

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/delete-cloud/next-prompt/internal/shim"
	"github.com/delete-cloud/next-prompt/internal/store"
)

func TestReportPairsNativeBeforeOrAfterPrimary(t *testing.T) {
	fixture := []store.Record{
		{"kind": "stop", "sid": "s", "stop_id": "stop", "ts": 10.0},
		{"kind": "prediction_alt", "stop_id": "stop", "text": "原生", "model_id": shim.NativeClaudeModel},
		{"kind": "prompt", "sid": "s", "prompt": "原生"},
		{"kind": "prediction", "stop_id": "stop", "text": "另外一个"},
		{"kind": "prediction_alt", "stop_id": "stop", "text": "另一条"},
	}
	serialized, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var parsed []store.Record
	if err := json.Unmarshal(serialized, &parsed); err != nil {
		t.Fatal(err)
	}
	pairs, dangling := reportPairs(parsed, 1)
	if len(pairs) != 1 || dangling != 0 || !reflect.DeepEqual(pairs[0].alternatives, []store.Record{parsed[1], parsed[4]}) ||
		store.Str(pairs[0].primary["text"]) != "另外一个" || reportMatch("ＡＰＩ！", "api") != "exact" ||
		reportMatch("继续跑测试", "继续跑一个测试") != "near" {
		t.Fatalf("historical pair: %v dangling=%d", pairs, dangling)
	}
}
