// watchdog-lambda monitors and alerts if something stops checking in
package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/akerl/go-lambda/apigw/events"
	"github.com/akerl/go-lambda/mux"
	"github.com/akerl/go-lambda/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/slack-go/slack"
)

func isCheckInput(r events.Request) bool {
	return strings.HasPrefix(r.Path, "/checks/")
}

func isScan(r events.Request) bool {
	return r.Path == "/scan" || r.Path == "/scan/"
}

func doesCheckExist(r events.Request) (events.Response, error) {
	requestKey := strings.TrimPrefix(r.Path, "/checks/")
	for _, c := range config.Checks {
		if requestKey == c.Key() {
			return events.Response{}, nil
		}
	}
	return events.Reject("invalid token")
}

func handleCheck(r events.Request) (events.Response, error) {
	params := events.Params{Request: &r}
	bucketName := params.Lookup("bucket")
	requestKeyPath := strings.TrimPrefix(r.Path, "/")
	stampSeconds := time.Now().Unix()

	err := s3.PutObject(
		bucketName, requestKeyPath, fmt.Sprintf("%d", stampSeconds))
	if err != nil {
		fmt.Printf("%s", err)
		return events.Fail("failed to write object")
	}

	return events.Succeed(fmt.Sprintf("check updated: %d", stampSeconds))
}

//revive:disable-next-line:cognitive-complexity
func handleScan(r events.Request) (events.Response, error) {
	params := events.Params{Request: &r}
	bucketName := params.Lookup("bucket")

	resultBuffer := make([]string, len(config.Checks))

	for i, c := range config.Checks {
		requestKeyPath := "checks/" + c.Key()
		stampBytes, err := s3.GetObject(bucketName, requestKeyPath)
		if err != nil {
			stampBytes = []byte("0")
			var nsk *types.NoSuchKey
			if !errors.As(err, &nsk) {
				fmt.Printf("failed parsing %s: %s", requestKeyPath, err)
			}
		}
		//revive:disable-next-line:add-constant
		stamp, err := strconv.ParseInt(string(stampBytes), 10, 64)
		if err != nil {
			stamp = 0
			fmt.Printf(
				"failed converting %s (%s): %s",
				requestKeyPath,
				stampBytes,
				err,
			)
		}
		last := time.Unix(stamp, 0)
		expiry := last.Add(time.Duration(c.Threshold) * time.Minute)
		now := time.Now()
		if expiry.Before(now) {
			resultBuffer[i] = fmt.Sprintf(
				"[Problem] Expired heartbeat for %s: %s",
				c.Name,
				last,
			)
			msg := slack.WebhookMessage{
				Text: resultBuffer[i],
			}
			err := slack.PostWebhook(config.SlackWebhook, &msg)
			if err != nil {
				fmt.Printf("%s", err)
				return events.Fail("failed posting message")
			}
		} else {
			resultBuffer[i] = fmt.Sprintf(
				"[Success] Fresh heartbeat for %s: %s",
				c.Name,
				last,
			)
		}
	}

	slices.Sort(resultBuffer)
	return events.Succeed(strings.Join(resultBuffer, "\n"))
}

func catchAll(r events.Request) (events.Response, error) {
	msg := fmt.Sprintf("no handler for path %s", r.Path)
	fmt.Println(msg)
	return events.Fail(msg)
}

func main() {
	var err error
	config, err = loadConfig()
	if err != nil {
		panic(err)
	}

	d := mux.NewDispatcher(
		&mux.SimpleReceiver{
			CheckFunc:  isCheckInput,
			HandleFunc: handleCheck,
			AuthFunc:   doesCheckExist,
		},
		&mux.SimpleReceiver{
			CheckFunc:  isScan,
			HandleFunc: handleScan,
		},
		&mux.SimpleReceiver{
			HandleFunc: catchAll,
		},
	)
	mux.Start(d)
}
