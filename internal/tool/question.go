package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/question"
	"github.com/ijkzen/artemis/protocol"
)

// QuestionAsker asks the user and blocks until the request is answered,
// dismissed, or cancelled. *question.Broker satisfies it.
type QuestionAsker interface {
	Ask(ctx context.Context, req question.AskRequest) (*protocol.QuestionRepliedData, error)
}

// Question is the question tool: one to four prompts that block the step until
// the user answers, dismisses them, or the execution ends.
type Question struct{}

// Name implements Tool.
func (*Question) Name() string { return "question" }

// Description implements Tool.
func (*Question) Description() string {
	return "Ask the user one to four questions and wait for the answers. Use it " +
		"when a decision is genuinely the user's, not to confirm routine work. " +
		"Each question has a short header, the question text, and up to four " +
		"options; a free-text answer is always available, so never add an " +
		"\"Other\" option. If you recommend an option, put it first and end its " +
		"label with (Recommended). Set multiple when more than one option may be " +
		"chosen. The call blocks until the user answers, dismisses the question " +
		"(Skip), or the run is interrupted; the answers arrive in this tool's result."
}

// InputSchema implements Tool.
func (*Question) InputSchema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "questions": {
      "type": "array",
      "minItems": 1,
      "maxItems": 4,
      "description": "One to four questions asked together.",
      "items": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "header":   {"type": "string", "minLength": 1, "maxLength": 30, "description": "Short label, 1-30 characters."},
          "question": {"type": "string", "minLength": 1, "maxLength": 2000, "description": "The question; markdown is allowed."},
          "options": {
            "type": "array",
            "maxItems": 4,
            "description": "Selectable options. A free-text answer is always available; do not add an Other option.",
            "items": {
              "type": "object",
              "additionalProperties": false,
              "properties": {
                "label":       {"type": "string", "minLength": 1, "maxLength": 60, "description": "Option label, ideally 1-5 words."},
                "description": {"type": "string", "maxLength": 200, "description": "Optional explanation of the option."}
              },
              "required": ["label"]
            }
          },
          "multiple": {"type": "boolean", "description": "Allow more than one option to be selected. Defaults to false."}
        },
        "required": ["header", "question"]
      }
    }
  },
  "required": ["questions"]
}`)
}

type questionPayload struct {
	Questions []questionPromptPayload `json:"questions"`
}

type questionPromptPayload struct {
	Header   string                  `json:"header"`
	Question string                  `json:"question"`
	Options  []questionOptionPayload `json:"options"`
	Multiple bool                    `json:"multiple"`
}

type questionOptionPayload struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// parseQuestionInput decodes the strict input shape and enforces the question
// limits before any side effect.
func parseQuestionInput(input json.RawMessage) ([]protocol.QuestionPromptData, *Error) {
	if len(input) == 0 {
		return nil, invalidInput("question", "input must be a JSON object")
	}
	if len(input) > question.MaxPayloadBytes {
		return nil, &Error{Type: "content_too_large", Message: "The question payload is larger than 32 KiB."}
	}
	var payload questionPayload
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return nil, invalidInput("question", "%v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, invalidInput("question", "unexpected trailing data")
	}

	switch {
	case len(payload.Questions) == 0:
		return nil, invalidInput("question", "questions must contain at least one prompt")
	case len(payload.Questions) > question.MaxQuestions:
		return nil, invalidInput("question", "at most %d questions are allowed", question.MaxQuestions)
	}

	prompts := make([]protocol.QuestionPromptData, len(payload.Questions))
	for i, raw := range payload.Questions {
		switch {
		case strings.TrimSpace(raw.Header) == "":
			return nil, invalidInput("question", "question %d header is required", i+1)
		case utf8.RuneCountInString(raw.Header) > question.MaxHeaderRunes:
			return nil, invalidInput("question", "question %d header is longer than %d characters", i+1, question.MaxHeaderRunes)
		case strings.TrimSpace(raw.Question) == "":
			return nil, invalidInput("question", "question %d text is required", i+1)
		case utf8.RuneCountInString(raw.Question) > question.MaxQuestionRunes:
			return nil, invalidInput("question", "question %d text is longer than %d characters", i+1, question.MaxQuestionRunes)
		case len(raw.Options) > question.MaxOptions:
			return nil, invalidInput("question", "question %d has more than %d options", i+1, question.MaxOptions)
		}
		options := make([]protocol.QuestionOptionData, len(raw.Options))
		for j, option := range raw.Options {
			switch {
			case strings.TrimSpace(option.Label) == "":
				return nil, invalidInput("question", "question %d option %d label is required", i+1, j+1)
			case utf8.RuneCountInString(option.Label) > question.MaxLabelRunes:
				return nil, invalidInput("question", "question %d option %d label is longer than %d characters", i+1, j+1, question.MaxLabelRunes)
			case utf8.RuneCountInString(option.Description) > question.MaxDescriptionRunes:
				return nil, invalidInput("question", "question %d option %d description is longer than %d characters", i+1, j+1, question.MaxDescriptionRunes)
			}
			options[j] = protocol.QuestionOptionData{Label: option.Label, Description: option.Description}
		}
		prompts[i] = protocol.QuestionPromptData{
			Header:   raw.Header,
			Question: raw.Question,
			Options:  options,
			Multiple: raw.Multiple,
		}
	}
	return prompts, nil
}

// Prepare implements Tool. The question permission is decided before the call
// blocks; the request itself is memory-only.
func (*Question) Prepare(input json.RawMessage, env *Env) (*Plan, error) {
	prompts, inputErr := parseQuestionInput(input)
	if inputErr != nil {
		return nil, inputErr
	}
	return &Plan{
		Checks: []permission.Check{{Action: permission.ActionQuestion, Resource: "*"}},
		Run: func(ctx context.Context) (*Result, error) {
			if env == nil || env.Questions == nil {
				return nil, &Error{Type: "internal_error", Message: "The question tool has no pending-question broker."}
			}
			reply, err := env.Questions.Ask(ctx, question.AskRequest{
				SessionID:   env.SessionID,
				WorkspaceID: env.WorkspaceID,
				ToolCallID:  env.CallID,
				MessageID:   env.MessageID,
				Questions:   prompts,
			})
			if err != nil {
				return nil, questionFailure(err)
			}
			return questionResult(prompts, reply), nil
		},
	}, nil
}

// questionFailure converts a broker outcome into a model-facing failure, or
// a control interrupt for a dismissal without a note (OpenCode V2). An
// execution interrupt (CancelInterrupted, whether delivered by the broker or
// by ctx cancellation) is deterministically an ordinary "aborted" failure
// without ErrControlInterrupt — never a bare-dismiss control decline.
func questionFailure(err error) error {
	var dismissed *question.DismissedError
	if errors.As(err, &dismissed) {
		if dismissed.Message == "" {
			return &controlInterruptError{message: "The user dismissed this question."}
		}
		return &Error{
			Type:    "question_dismissed",
			Message: "The user dismissed the question.\n" + dismissed.Message,
		}
	}
	var cancelled *question.CancelledError
	if errors.As(err, &cancelled) {
		switch cancelled.Reason {
		case question.CancelTimeout:
			return &Error{
				Type:    "question_timeout",
				Message: "The question timed out before it was answered. Continue without the answer.",
			}
		case question.CancelShutdown:
			return &Error{
				Type:    "shutdown",
				Message: "The question was cancelled because the server is shutting down.",
			}
		default:
			// question.CancelInterrupted (and any future cancel reason).
			return &Error{
				Type:    "aborted",
				Message: "The question was cancelled because the execution was interrupted.",
			}
		}
	}
	return err
}

// questionMetadata is the structured result of an answered question.
type questionMetadata struct {
	Answers [][]string `json:"answers"`
}

// questionResult formats the answers for the model and the UI.
func questionResult(prompts []protocol.QuestionPromptData, reply *protocol.QuestionRepliedData) *Result {
	answers := make([][]string, len(prompts))
	parts := make([]string, len(prompts))
	for i, prompt := range prompts {
		answer := "(no answer)"
		if i < len(reply.Answers) {
			answers[i] = reply.Answers[i]
			if len(reply.Answers[i]) > 0 {
				answer = strings.Join(reply.Answers[i], ", ")
			}
		}
		parts[i] = fmt.Sprintf("%q=%q", prompt.Question, answer)
	}
	text := "User has answered your questions: " + strings.Join(parts, ", ") +
		".\nYou can now continue with the user's answers in mind."
	metadata, err := json.Marshal(questionMetadata{Answers: answers})
	if err != nil {
		// The metadata is a plain struct of strings; encoding cannot fail.
		panic("tool: encode question metadata: " + err.Error())
	}
	return &Result{
		Content:  []protocol.ToolContentPart{{Type: "text", Text: text}},
		Metadata: metadata,
	}
}
