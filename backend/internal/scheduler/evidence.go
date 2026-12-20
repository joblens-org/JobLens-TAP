package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
)

// ErrInvalidJobEvidence 阻止将上游失败或畸形身份视为可回退的不存在。
var ErrInvalidJobEvidence = errors.New("invalid scheduler job evidence")

var errJobIDMismatch = errors.New("scheduler response job ID mismatch")

func decodeSlurmJobs(reader io.Reader) ([]map[string]any, error) {
	var body struct {
		Jobs   []map[string]any  `json:"jobs"`
		Errors []json.RawMessage `json:"errors"`
	}
	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(&body); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidJobEvidence, err)
	}
	if body.Jobs == nil || len(body.Errors) > 0 {
		return nil, ErrInvalidJobEvidence
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, ErrInvalidJobEvidence
	}
	for _, raw := range body.Jobs {
		if raw == nil {
			return nil, ErrInvalidJobEvidence
		}
	}
	return body.Jobs, nil
}

func validCondorIdentity(raw map[string]any) bool {
	return validSchedulerInteger(raw["clusterid"]) && validSchedulerInteger(raw["procid"]) && strValue(raw["owner"]) != ""
}

func validSchedulerInteger(value any) bool {
	switch number := value.(type) {
	case float64:
		return number >= 0 && number < 1<<53 && math.Trunc(number) == number
	case string:
		parsed, err := strconv.ParseUint(number, 10, 53)
		return err == nil && strconv.FormatUint(parsed, 10) == number
	default:
		return false
	}
}

func ownedJob(job *Job, err error, username string) (bool, error) {
	if errors.Is(err, errJobIDMismatch) {
		return false, nil
	}
	return err == nil && job != nil && job.Owner == username, err
}
