package alert

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/m-mizutani/goerr/v2"
	"github.com/m-mizutani/leveret/pkg/adapter"
	"github.com/m-mizutani/leveret/pkg/model"
	"github.com/m-mizutani/leveret/pkg/utils/logging"
	"google.golang.org/genai"
)

// プロンプトテンプレートファイルを埋め込み
// //go:embed prompt/title.md

// var titlePromptRaw string

// プロンプトテンプレートをパースして準備
// var titlePromptTmpl = template.Must(template.New("title").Parse(titlePromptRaw))

//go:embed prompt/summary.md
var summaryPromptRaw string

var summaryPromptTmpl = template.Must(template.New("summary").Parse(summaryPromptRaw))

const maxTitleLength = 100

type alertSummary struct {
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Attributes  []*model.Attribute `json:"attributes"`
}

func (u *UseCase) Insert(
	ctx context.Context,
	data any,
) (*model.Alert, error) {
	alert := &model.Alert{
		ID:        model.NewAlertID(),
		Data:      data,
		CreatedAt: time.Now(),
	}

	jsonData, err := json.Marshal(data)
	if err != nil {
		return nil, goerr.Wrap(err, "failed to marshal alert data")
	}

	// title, err := generateTitle(ctx, u.gemini, string(jsonData), 255)
	// if err != nil {
	// 	return nil, goerr.Wrap(err, "failed to generate title")
	// }
	// alert.Title = title

	// description, err := generateDescription(ctx, u.gemini, string(jsonData))
	// if err != nil {
	// 	return nil, goerr.Wrap(err, "failed to generate description")
	// }
	// alert.Description = description

	summary, err := generateSummary(ctx, u.gemini, string(jsonData))
	if err != nil {
		return nil, goerr.Wrap(err, "failed to generate summary")
	}
	alert.Title = summary.Title
	alert.Description = summary.Description
	alert.Attributes = summary.Attributes

	if err := u.repo.PutAlert(ctx, alert); err != nil {
		return nil, err
	}

	return alert, nil
}

func (s *alertSummary) validate() error {
	if len(s.Title) > maxTitleLength {
		return goerr.New("title exceeds maximum length")
	}
	if s.Title == "" {
		return goerr.New("title is empty")
	}
	if s.Description == "" {
		return goerr.New("description is empty")
	}
	return nil
}

func generateSummary(ctx context.Context, gemini adapter.Gemini, alertData string) (*alertSummary, error) {

	const maxRetries = 3
	var failedExamples []string
	logger := logging.From(ctx)

	for attempt := 0; attempt < maxRetries; attempt++ {
		var buf bytes.Buffer
		if err := summaryPromptTmpl.Execute(&buf, map[string]any{
			"MaxTitleLength": maxTitleLength,
			"AlertData":      alertData,
			"FailedExamples": failedExamples,
		}); err != nil {
			return nil, goerr.Wrap(err, "failed to execute summary prompt template")
		}

		contents := []*genai.Content{
			{
				Role: "user",
				Parts: []*genai.Part{
					{Text: buf.String()},
				},
			},
		}

		maxLen := int64(maxTitleLength)
		config := &genai.GenerateContentConfig{
			ResponseMIMEType: "application/json",
			ResponseSchema: &genai.Schema{
				Type: genai.TypeObject,
				Properties: map[string]*genai.Schema{
					"title": {
						Type:        genai.TypeString,
						Description: "Short title for the alert",
						MaxLength:   &maxLen,
					},
					"description": {
						Type:        genai.TypeString,
						Description: "Detailed description (2-3 sentences) for the alert",
					},
					"attributes": {
						Type:        genai.TypeArray,
						Description: "Most critical attributes essential for investigation: IOCs and key contextual information only",
						Items: &genai.Schema{
							Type: genai.TypeObject,
							Properties: map[string]*genai.Schema{
								"key": {
									Type:        genai.TypeString,
									Description: "Attribute name in snake_case (e.g., 'source_ip', 'user_name', 'error_count')",
								},
								"value": {
									Type:        genai.TypeString,
									Description: "Attribute value as a string",
								},
								"type": {
									Type:        genai.TypeString,
									Description: "Most specific attribute type: 'ip_address', 'domain', 'hash', 'url', 'number', or 'string' for general text",
									Enum:        []string{"string", "number", "ip_address", "domain", "hash", "url"},
								},
							},
							Required: []string{"key", "value", "type"},
						},
					},
				},
				Required: []string{"title", "description", "attributes"},
			},
		}

		resp, err := gemini.GenerateContent(ctx, contents, config)
		if err != nil {
			return nil, goerr.Wrap(err, "failed to generate title")
		}

		if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil || len(resp.Candidates[0].Content.Parts) == 0 {
			return nil, goerr.New("invalid response from Gemini")
		}

		rawJson := resp.Candidates[0].Content.Parts[0].Text

		var summary alertSummary
		if err := json.Unmarshal([]byte(rawJson), &summary); err != nil {
			return nil, goerr.Wrap(err, "invalid response structure from gemini", goerr.V("text", rawJson))

		}

		if prettyJSON, err := json.MarshalIndent(summary, "", "  "); err == nil {
			fmt.Printf("parsed summary JSON: %s/n", string(prettyJSON))
		}

		if err := summary.validate(); err != nil {
			logger.Warn("summary validation failed, retrying", "error", err.Error(), "summary", summary)
			failedExamples = append(failedExamples, err.Error())
			continue
		}

		logger.Debug("summary accepted", "title", summary.Title, "description_length", len(summary.Description))
		return &summary, nil
	}

	return nil, goerr.New("failed to generate valid summary within length limit after retries")
}

// func generateTitle(ctx context.Context, gemini adapter.Gemini, alertData string, maxLength int) (string, error) {
// 	// prompt := "Generate a short title (less than 100 characters) for this security alert. Return only the title without any explanation:\n\n" + alertData

// 	const maxRetries = 3

// 	var failedExamples []struct {
// 		Title  string
// 		Length int
// 	}

// 	logger := logging.From(ctx)

// 	for attempt := 0; attempt < maxRetries; attempt++ {
// 		var buf bytes.Buffer
// 		if err := titlePromptTmpl.Execute(&buf, map[string]any{
// 			"MaxLength":      maxLength,
// 			"AlertData":      alertData,
// 			"FailedExamples": failedExamples,
// 		}); err != nil {
// 			return "", goerr.Wrap(err, "failed to execute title prompt template")
// 		}

// 		contents := []*genai.Content{
// 			{
// 				Role: "user",
// 				Parts: []*genai.Part{
// 					{Text: buf.String()},
// 				},
// 			},
// 		}
// 		// タイトルを生成
// 		resp, err := gemini.GenerateContent(ctx, contents, nil)
// 		if err != nil {
// 			return "", goerr.Wrap(err, "failed to generate content for title")
// 		}

// 		// レスポンスの構造を検証
// 		if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil || len(resp.Candidates[0].Content.Parts) == 0 {
// 			return "", goerr.New("invalid response from Gemini for title generation")
// 		}

// 		// 生成されたタイトルを取得
// 		title := strings.TrimSpace(resp.Candidates[0].Content.Parts[0].Text)

// 		// タイトルの長さを検証
// 		if len(title) < maxLength {
// 			logger.Debug("title accepted", "title", title)
// 			return title, nil
// 		}

// 		// 文字数超過の場合は失敗例に追加してリトライ
// 		logger.Warn("title too long, retrying", "title", title, "length", len(title), "maxLength", maxLength)
// 		failedExamples = append(failedExamples, struct {
// 			Title  string
// 			Length int
// 		}{
// 			title, len(title),
// 		},
// 		)
// 	}

// 	return "", goerr.New("failed to generate title within length limit after retries")
// 	// }

// 	// contents := []*genai.Content{
// 	// 	{
// 	// 		Role:  "user",
// 	// 		Parts: []*genai.Part{{Text: prompt}},
// 	// 	},
// 	// }

// 	// resp, err := gemini.GenerateContent(ctx, contents, nil)
// 	// if err != nil {
// 	// 	return "", goerr.Wrap(err, "failed to generate title")
// 	// }

// 	// if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil || len(resp.Candidates[0].Content.Parts) == 0 {
// 	// 	return "", goerr.New("invalid response from Gemini")
// 	// }

// 	// return strings.TrimSpace(resp.Candidates[0].Content.Parts[0].Text), nil
// }

func generateDescription(ctx context.Context, gemini adapter.Gemini, alertData string) (string, error) {
	prompt := "Generate a detailed description for this security alert. Return only the description without any explanation:\n\n" + alertData

	contents := []*genai.Content{
		{
			Role:  "user",
			Parts: []*genai.Part{{Text: prompt}},
		},
	}

	resp, err := gemini.GenerateContent(ctx, contents, nil)
	if err != nil {
		return "", goerr.Wrap(err, "failed to generate title")
	}

	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil || len(resp.Candidates[0].Content.Parts) == 0 {
		return "", goerr.New("invalid response from Gemini")
	}

	return strings.TrimSpace(resp.Candidates[0].Content.Parts[0].Text), nil
}
