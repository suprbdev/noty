package notify_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"

	"github.com/suprbdev/noty/notify"
)

func Example() {
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Printf("webhook received: %s\n", body)
	}))
	defer webhook.Close()

	cfg, err := notify.Parse([]byte(`
defaults:
  channel: slack
vars:
  environment: prod
channels:
  slack:
    type: http
    url: ${SLACK_WEBHOOK_URL}
    body: '{"text": {{ json (printf "[%s] %s" .Vars.environment .Message) }}}'
`), notify.WithLookupEnv(func(name string) (string, bool) {
		if name == "SLACK_WEBHOOK_URL" {
			return webhook.URL, true
		}
		return "", false
	}))
	if err != nil {
		log.Fatal(err)
	}

	client, err := notify.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	res, err := client.Send(context.Background(), notify.Message{Text: "deploy finished"})
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range res.Channels {
		fmt.Printf("%s: attempts=%d err=%v\n", r.Channel, r.Attempts, r.Err)
	}
	// Output:
	// webhook received: {"text": "[prod] deploy finished"}
	// slack: attempts=1 err=<nil>
}

func ExampleClient_Send_dryRun() {
	cfg, err := notify.Parse([]byte(`
channels:
  ops:
    type: exec
    command: /usr/local/bin/page-oncall
    args: ["--severity", "{{ .Vars.severity }}", "{{ .Subject }}"]
`))
	if err != nil {
		log.Fatal(err)
	}
	client, err := notify.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	res, err := client.Send(context.Background(), notify.Message{
		Channels: []string{"ops"},
		Subject:  "db-1 unreachable",
		Text:     "connection refused",
		Vars:     map[string]string{"severity": "high"},
		DryRun:   true,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.Channels[0].Description)
	// Output:
	// exec /usr/local/bin/page-oncall --severity high db-1 unreachable (stdin: 18 bytes)
}

func ExampleConfig_Channels() {
	cfg, err := notify.Parse([]byte(`
defaults:
  channel: slack
channels:
  slack: {type: http, url: "https://hooks.example.com/x"}
  email: {type: smtp, host: smtp.example.com, from: alerts@example.com}
`))
	if err != nil {
		log.Fatal(err)
	}
	for _, ch := range cfg.Channels() {
		fmt.Println(ch.Name, ch.Type, ch.Default)
	}
	// Output:
	// email smtp false
	// slack http true
}
