package api

import (
	"api-server/models"
	"bytes"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"go.uber.org/zap"
)

func TestControllerValueSpecification(t *testing.T) {
	min, max, step := 16.0, 30.0, 0.1
	for _, tt := range []struct {
		name  string
		spec  models.Spec
		value float64
		valid bool
	}{
		{"bool zero", models.Spec{Format: models.Bool}, 0, true},
		{"bool one", models.Spec{Format: models.Bool}, 1, true},
		{"invalid bool", models.Spec{Format: models.Bool}, 2, false},
		{"int", models.Spec{Format: models.Int, Min: &min, Max: &max, Step: &step}, 20, true},
		{"fractional int", models.Spec{Format: models.Int, Min: &min, Max: &max, Step: &step}, 20.5, false},
		{"decimal step", models.Spec{Format: models.Float, Min: &min, Max: &max, Step: &step}, 22.1, true},
		{"minimum", models.Spec{Format: models.Float, Min: &min, Max: &max, Step: &step}, 16, true},
		{"maximum", models.Spec{Format: models.Float, Min: &min, Max: &max, Step: &step}, 30, true},
		{"below minimum", models.Spec{Format: models.Float, Min: &min, Max: &max, Step: &step}, 15.9, false},
		{"above maximum", models.Spec{Format: models.Float, Min: &min, Max: &max, Step: &step}, 30.1, false},
		{"off step", models.Spec{Format: models.Float, Min: &min, Max: &max, Step: &step}, 22.15, false},
		{"list member", models.Spec{Format: models.List, List: []models.SpecListItem{{Value: -1}, {Value: 2}}}, -1, true},
		{"not list member", models.Spec{Format: models.List, List: []models.SpecListItem{{Value: -1}, {Value: 2}}}, 0, false},
		{"missing spec", models.Spec{}, 0, false},
		{"incomplete spec", models.Spec{Format: models.Float}, 0, false},
		{"NaN", models.Spec{Format: models.Bool}, math.NaN(), false},
		{"infinity", models.Spec{Format: models.Bool}, math.Inf(1), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := validControllerValue(tt.spec, tt.value); got != tt.valid {
				t.Fatalf("valid = %v, want %v", got, tt.valid)
			}
		})
	}
}

func TestMissingControllerValueRejectedBeforeDependencies(t *testing.T) {
	handler := &DevicesValues{logger: zap.NewNop().Sugar(), validate: validator.New()}
	router := gin.New()
	router.POST("/devices/:id/values", handler.PostValuesDevice)
	for _, value := range []string{"", `,"value":null`} {
		body := `[{"featureUuid":"feature","type":"controller","name":"on"` + value + `}]`
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/devices/012345678901234567890123/values", bytes.NewBufferString(body))
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("missing/null value returned %d", recorder.Code)
		}
	}
	zero := 0.0
	if err := handler.validate.Struct(deviceFeatureValueReq{FeatureUUID: "feature", Type: models.Controller, Name: "on", Value: &zero}); err != nil {
		t.Fatalf("explicit zero rejected: %v", err)
	}
}

func TestControllerBatchValidatedAgainstStoredSpec(t *testing.T) {
	zero, invalid := 0.0, 2.0
	device := models.Device{Features: []models.Feature{{UUID: "feature", Type: models.Controller, Name: "on", Enable: true, Spec: models.Spec{Format: models.Bool}}}}
	states := []deviceFeatureValueReq{
		{FeatureUUID: "feature", Type: models.Controller, Name: "on", Value: &zero},
		{FeatureUUID: "feature", Type: models.Controller, Name: "on", Value: &invalid},
	}
	if err := (&DevicesValues{}).validateFeatureStatesForDevice(&device, states); err == nil {
		t.Fatal("batch containing invalid value accepted")
	}
}
