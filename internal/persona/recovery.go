package persona

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/c360studio/semmachina/internal/modelwire"
	"github.com/c360studio/semmachina/internal/payload"
)

const (
	// RunnerRecoveryBucket is the chunked JetStream ObjectStore bucket used to
	// persist pending spend events and completed responses only when spend
	// publication is outstanding. Ordinary successful tasks never write to or
	// delete from this bucket.
	RunnerRecoveryBucket = "PERSONA_RUNNER_RECOVERY"

	recoveryObjectPrefix = "recovery/"
)

type pendingSpend struct {
	MsgID string `json:"msg_id"`
	Data  []byte `json:"data"`
}

type recoveryRecord struct {
	TaskID    string                            `json:"task_id"`
	Role      string                            `json:"role"`
	Iteration int                               `json:"iteration"`
	Messages  []modelwire.Message               `json:"messages,omitempty"`
	Resp      *modelwire.ChatCompletionResponse `json:"resp,omitempty"`
	CallErr   string                            `json:"call_err,omitempty"`
	TimedOut  bool                              `json:"timed_out,omitempty"`
	SpendOnly bool                              `json:"spend_only,omitempty"`
	Spends    []pendingSpend                    `json:"spends"`
}

type loadedRecovery struct {
	record      *recoveryRecord
	version     string
	unpersisted bool
}

type recoveryStore interface {
	Load(ctx context.Context, taskID string) (data []byte, version string, found bool, err error)
	Save(ctx context.Context, taskID string, data []byte) (version string, err error)
	Retire(ctx context.Context, taskID, expectedVersion string) error
}

type objectRecoveryStore struct {
	client *natsclient.Client
	bucket string
}

func recoveryObjectName(taskID string) string {
	sum := sha256.Sum256([]byte(taskID))
	return recoveryObjectPrefix + hex.EncodeToString(sum[:])
}

func (s *objectRecoveryStore) Load(ctx context.Context, taskID string) ([]byte, string, bool, error) {
	js, err := s.client.JetStream()
	if err != nil {
		return nil, "", false, fmt.Errorf("open jetstream for recovery read: %w", err)
	}
	obs, err := js.ObjectStore(ctx, s.bucket)
	if err != nil {
		if errors.Is(err, jetstream.ErrBucketNotFound) {
			return nil, "", false, nil
		}
		return nil, "", false, fmt.Errorf("open recovery object store %s: %w", s.bucket, err)
	}
	res, err := obs.Get(ctx, recoveryObjectName(taskID))
	if err != nil {
		if errors.Is(err, jetstream.ErrObjectNotFound) {
			return nil, "", false, nil
		}
		return nil, "", false, fmt.Errorf("read recovery object for %s: %w", taskID, err)
	}
	defer func() { _ = res.Close() }()

	info, err := res.Info()
	if err != nil {
		return nil, "", false, fmt.Errorf("read recovery object info for %s: %w", taskID, err)
	}
	data, err := io.ReadAll(res)
	if err != nil {
		return nil, "", false, fmt.Errorf("read recovery object body for %s: %w", taskID, err)
	}
	return data, info.NUID, true, nil
}

func (s *objectRecoveryStore) Save(ctx context.Context, taskID string, data []byte) (string, error) {
	js, err := s.client.JetStream()
	if err != nil {
		return "", fmt.Errorf("open jetstream for recovery write: %w", err)
	}
	obs, err := js.ObjectStore(ctx, s.bucket)
	if err != nil {
		if !errors.Is(err, jetstream.ErrBucketNotFound) {
			return "", fmt.Errorf("open recovery object store %s: %w", s.bucket, err)
		}
		obs, err = js.CreateObjectStore(ctx, jetstream.ObjectStoreConfig{
			Bucket:      s.bucket,
			Description: "Chunked pending spend and outcome recovery records for persona runner",
		})
		if err != nil {
			return "", fmt.Errorf("create recovery object store %s: %w", s.bucket, err)
		}
	}
	info, err := obs.PutBytes(ctx, recoveryObjectName(taskID), data)
	if err != nil {
		return "", fmt.Errorf("put recovery object for %s: %w", taskID, err)
	}
	return info.NUID, nil
}

func (s *objectRecoveryStore) Retire(ctx context.Context, taskID, expectedVersion string) error {
	if expectedVersion == "" {
		return nil
	}
	js, err := s.client.JetStream()
	if err != nil {
		return fmt.Errorf("open jetstream for recovery retire: %w", err)
	}
	obs, err := js.ObjectStore(ctx, s.bucket)
	if err != nil {
		if errors.Is(err, jetstream.ErrBucketNotFound) {
			return nil
		}
		return fmt.Errorf("open recovery object store %s: %w", s.bucket, err)
	}
	name := recoveryObjectName(taskID)
	cur, err := obs.GetInfo(ctx, name)
	if err != nil {
		if errors.Is(err, jetstream.ErrObjectNotFound) {
			return nil
		}
		return fmt.Errorf("stat recovery object for %s: %w", taskID, err)
	}
	if cur.NUID != expectedVersion {
		// A newer recovery record superseded this version; leave it intact.
		return nil
	}
	if err := obs.Delete(ctx, name); err != nil && !errors.Is(err, jetstream.ErrObjectNotFound) {
		return fmt.Errorf("delete recovery object for %s: %w", taskID, err)
	}
	// Purge the rolled-up delete-marker metadata subject so retiring genuine
	// recovery records leaves bounded (zero-entry) storage in OBJ_<bucket>.
	if stream, err := js.Stream(ctx, "OBJ_"+s.bucket); err == nil {
		metaSubj := fmt.Sprintf("$O.%s.M.%s", s.bucket, base64.URLEncoding.EncodeToString([]byte(name)))
		_ = stream.Purge(ctx, jetstream.WithPurgeSubject(metaSubj))
	}
	return nil
}

func decodeAndValidateRecovery(
	data []byte,
	task *payload.TaskMessage,
	budget int,
	decoder *message.Decoder,
) (*recoveryRecord, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var rec recoveryRecord
	if err := dec.Decode(&rec); err != nil {
		return nil, fmt.Errorf("decode recovery record: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("recovery record contains trailing JSON data")
	}
	if err := validateRecoveryRecord(&rec, task, budget, decoder); err != nil {
		return nil, err
	}
	return &rec, nil
}

func validateRecoveryRecord(
	rec *recoveryRecord,
	task *payload.TaskMessage,
	budget int,
	decoder *message.Decoder,
) error {
	if rec == nil {
		return errors.New("recovery record is nil")
	}
	if rec.TaskID != task.TaskID {
		return fmt.Errorf("recovery record task_id %q does not match task %q", rec.TaskID, task.TaskID)
	}
	if rec.Role != task.Role {
		return fmt.Errorf("recovery record role %q does not match task role %q", rec.Role, task.Role)
	}
	if rec.Iteration < 1 || rec.Iteration > budget {
		return fmt.Errorf("recovery record iteration %d out of range [1,%d]", rec.Iteration, budget)
	}
	if len(rec.Spends) == 0 {
		return errors.New("recovery record must carry at least one pending spend event")
	}
	for i, sp := range rec.Spends {
		if strings.TrimSpace(sp.MsgID) == "" {
			return fmt.Errorf("recovery spend[%d] has empty msg_id", i)
		}
		if len(sp.Data) == 0 {
			return fmt.Errorf("recovery spend[%d] has empty payload", i)
		}
		decoded, err := decoder.Decode(sp.Data)
		if err != nil {
			return fmt.Errorf("recovery spend[%d] decode failed: %w", i, err)
		}
		ev, ok := decoded.Payload().(*payload.ModelCallEvent)
		if !ok {
			return fmt.Errorf("recovery spend[%d] payload is %T, want *payload.ModelCallEvent", i, decoded.Payload())
		}
		if err := ev.Validate(); err != nil {
			return fmt.Errorf("recovery spend[%d] invalid: %w", i, err)
		}
		if ev.TaskID != task.TaskID || ev.Role != task.Role {
			return fmt.Errorf("recovery spend[%d] binding (%s/%s) does not match task (%s/%s)",
				i, ev.TaskID, ev.Role, task.TaskID, task.Role)
		}
	}
	switch {
	case rec.SpendOnly:
		if rec.Resp != nil || rec.CallErr != "" {
			return errors.New("spend-only recovery record must not carry a response or call error")
		}
	case rec.CallErr != "":
		if rec.Resp != nil {
			return errors.New("error recovery record must not also carry a response")
		}
	default:
		if rec.Resp == nil || len(rec.Resp.Choices) == 0 || rec.Resp.Choices[0].Message == nil {
			return errors.New("completion recovery record must carry at least one choice with a message")
		}
	}
	return nil
}

func newRecoveryRecord(
	task *payload.TaskMessage,
	iteration int,
	messages []modelwire.Message,
	resp *modelwire.ChatCompletionResponse,
	callErr error,
	spendOnly bool,
	spends []pendingSpend,
) *recoveryRecord {
	rec := &recoveryRecord{
		TaskID:    task.TaskID,
		Role:      task.Role,
		Iteration: iteration,
		Messages:  cloneMessages(messages),
		Resp:      resp,
		SpendOnly: spendOnly,
		Spends:    spends,
	}
	if !spendOnly && callErr != nil {
		rec.CallErr = callErr.Error()
		rec.TimedOut = errors.Is(callErr, context.DeadlineExceeded)
	}
	return rec
}

func (rec *recoveryRecord) reconstructErr() error {
	if rec.CallErr == "" {
		return nil
	}
	if rec.TimedOut {
		return fmt.Errorf("%s: %w", rec.CallErr, context.DeadlineExceeded)
	}
	return errors.New(rec.CallErr)
}
