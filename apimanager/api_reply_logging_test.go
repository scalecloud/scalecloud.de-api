package apimanager

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/scalecloud/scalecloud.de-api/stripemanager"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestWriteReplyRedactsClientSecretsFromLogs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const clientSecret = "pi_secret_value"
	replies := []interface{}{
		stripemanager.CheckoutCreateSubscriptionReply{ClientSecret: clientSecret},
		stripemanager.CheckoutSetupIntentReply{ClientSecret: clientSecret},
		stripemanager.ChangePaymentReply{ClientSecret: clientSecret},
		stripemanager.OpenCloudSubscriptionQuantityUpdateReply{ClientSecret: clientSecret},
		stripemanager.OpenCloudSubscriptionQuantityStatusReply{ClientSecret: clientSecret},
	}

	for _, reply := range replies {
		core, observedLogs := observer.New(zap.InfoLevel)
		api := &Api{log: zap.New(core)}
		response := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(response)
		api.writeReply(context, reply)

		if !strings.Contains(response.Body.String(), clientSecret) {
			t.Fatalf("client secret was not present in the API response for %T", reply)
		}
		logJSON, err := json.Marshal(observedLogs.All()[0].ContextMap())
		if err != nil {
			t.Fatalf("marshal logged fields for %T: %v", reply, err)
		}
		if strings.Contains(string(logJSON), clientSecret) {
			t.Errorf("client secret was written to logs for %T", reply)
		}
	}
}
