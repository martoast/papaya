package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenRouterCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
		 {"id":"z-ai/glm-5.3","name":"Z.ai: GLM 5.3","supported_parameters":["tools"],"created":2},
		 {"id":"z-ai/glm-5.3:free","name":"Z.ai: GLM 5.3","supported_parameters":["tools"],"created":2},
		 {"id":"z-ai/glm-5.3:batch","name":"b","supported_parameters":["tools"],"created":2},
		 {"id":"~z-ai/glm-latest","name":"alias","supported_parameters":["tools"],"created":3},
		 {"id":"deepseek/deepseek-v4","name":"DeepSeek V4","supported_parameters":["tools"],"created":1},
		 {"id":"deepseek/no-tools","name":"x","supported_parameters":[],"created":5},
		 {"id":"openai/gpt-9","name":"GPT","supported_parameters":["tools"],"created":9}]}`))
	}))
	defer srv.Close()
	ms, err := fetchOpenRouterModels(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range ms {
		ids = append(ids, m.ID+"|"+m.Label)
	}
	want := []string{"z-ai/glm-5.3|Z.ai: GLM 5.3", "z-ai/glm-5.3:free|Z.ai: GLM 5.3 (free)", "deepseek/deepseek-v4|DeepSeek V4"}
	if len(ids) != len(want) {
		t.Fatalf("models %q, want %q", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("models %q, want %q", ids, want)
		}
	}
	if !ms[1].IsDefault || ms[0].IsDefault {
		t.Fatalf("the free model is not the default: %+v", ms)
	}
}
