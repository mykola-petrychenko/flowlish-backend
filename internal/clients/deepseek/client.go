package deepseek

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"flowlishapi/internal/config"
	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/core/ports"
)

// Client is a chat-completions based client for the DeepSeek API.
type Client struct {
	apiKey     string
	apiURL     string
	httpClient *http.Client
}

// NewClient builds a DeepSeek client from the worker configuration.
func NewClient(cfg config.WorkerConfig) (ports.DeepSeekClient, error) {
	if cfg.DeepSeekAPIKey == "" {
		return nil, errors.New("DEEPSEEK_API_KEY must be provided")
	}
	return &Client{
		apiKey: cfg.DeepSeekAPIKey,
		apiURL: "https://api.deepseek.com/chat/completions",
		httpClient: &http.Client{
			Timeout: 240 * time.Second,
		},
	}, nil
}

// GenerateDialoguesForSense asks the model for count short dialogues illustrating word in the given sense.
func (g *Client) GenerateDialoguesForSense(ctx context.Context, word *domain.Word, sense *domain.Sense, count int) ([]domain.GeneratedContent, error) {
	prompt := g.buildPromptForSense(word, sense, count)

	body, err := g.sendAndRead(ctx, prompt, word.Text, "dialogue_generation")
	if err != nil {
		return nil, err
	}

	var outer struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &outer); err != nil {
		return nil, fmt.Errorf("unmarshal outer response: %w", err)
	}
	if len(outer.Choices) == 0 {
		return nil, errors.New("no choices in AI response")
	}

	innerContent := outer.Choices[0].Message.Content
	cleanedJson, found := extractJSONBlock(innerContent)
	if !found {
		cleanedJson = innerContent
	}

	var fullResponse struct {
		Dialogues []domain.GeneratedContent `json:"dialogues"`
	}

	if err := json.Unmarshal([]byte(cleanedJson), &fullResponse); err != nil {
		slog.Error("Failed to unmarshal inner JSON", "word", word.Text, "json", cleanedJson, "error", err)
		return nil, fmt.Errorf("unmarshal inner markup json: %w", err)
	}

	// Not strict: the model is asked for `count` dialogues but may return a different number.
	if len(fullResponse.Dialogues) == 0 {
		return nil, fmt.Errorf("AI returned 0 dialogues for sense %s", sense.Hash)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	for i := range fullResponse.Dialogues {
		fullResponse.Dialogues[i].GeneratedAt = now
	}

	return fullResponse.Dialogues, nil
}

// ClassifySenses asks the model to assign CEFR levels to a word's WordNet senses and returns the raw JSON.
func (g *Client) ClassifySenses(ctx context.Context, word string, pos string, senses []string) (string, error) {
	prompt := g.buildClassificationPrompt(word, pos, senses)
	slog.Debug("--- FULL PROMPT SENT TO AI (Classification) ---", "word", word, "prompt", prompt)

	body, err := g.sendAndRead(ctx, prompt, word, "classification")
	if err != nil {
		return "", err
	}
	slog.Debug("--- FULL RAW RESPONSE FROM AI ---", "word", word, "raw_response", string(body))

	var outer struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &outer); err != nil {
		return "", fmt.Errorf("unmarshal outer response: %w (raw body: %s)", err, string(body))
	}
	if len(outer.Choices) == 0 {
		return "", errors.New("no choices in AI response")
	}

	innerContent := outer.Choices[0].Message.Content

	cleanedJson, found := extractJSONBlock(innerContent)
	if !found {
		slog.Error("No JSON block found in AI classification response", "word", word, "content", innerContent)
		return "", errors.New("no JSON block in content")
	}

	return cleanedJson, nil
}

// sendAndRead builds the request for the given taskType, sends it, and returns the raw response body.
func (g *Client) sendAndRead(ctx context.Context, prompt, wordForLogging string, taskType string) ([]byte, error) {

	var finalPrompt string
	var systemContent string
	var modelName string

	if taskType == "classification" {
		finalPrompt = prompt
		systemContent = "You are a helpful assistant. Your task is to analyze definitions and return ONLY a valid JSON object according to the user's schema."
		modelName = "deepseek-chat"

	} else {
		finalPrompt = prompt + "\n\n---\n\n" +
			`**FINAL TASK EXECUTION:**
Generate the 2 dialogues for the INPUT DATA provided above.
**CRITICAL RE-CONFIRMATION OF RULE 1:** Your HIGHEST priority is the **CATEGORICAL NAME PROHIBITION**.
DO NOT use 'Anna', 'Mark', or ANY other proper name.
DO NOT create contexts asking for a name.`

		systemContent = "You are a technical scriptwriter assistant. Your task is to generate ONLY a single, valid JSON object based on the user's rules."
		modelName = "deepseek-chat"
	}

	reqBody := map[string]interface{}{
		"model":       modelName,
		"temperature": 0.0,
		"messages": []map[string]string{
			{"role": "system", "content": systemContent},
			{"role": "user", "content": finalPrompt},
		},
	}
	data, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", g.apiURL, bytes.NewBuffer(data))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.apiKey)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		slog.Error("AI API request failed", "word", wordForLogging, "error", err)
		return nil, fmt.Errorf("API request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		slog.Error("AI API returned non-200 status", "word", wordForLogging, "status_code", resp.StatusCode, "response_body", string(body))
		return nil, fmt.Errorf("API returned status %d: %s", resp.StatusCode, string(body))
	}
	return body, nil
}

// extractJSONBlock pulls a JSON object or array out of a model response, preferring a ```json fenced block
// and falling back to the first balanced {...} or [...] found in the raw text.
func extractJSONBlock(s string) (string, bool) {
	startMarker := "```json"
	endMarker := "```"
	start := strings.Index(s, startMarker)

	if start == -1 {
		startObj := strings.Index(s, "{")
		startArr := strings.Index(s, "[")

		if startObj != -1 && (startArr == -1 || startObj < startArr) {
			start = startObj
			end := strings.LastIndex(s, "}")
			if end == -1 || end < start {
				return "", false
			}
			return s[start : end+1], true

		} else if startArr != -1 {
			start = startArr
			end := strings.LastIndex(s, "]")
			if end == -1 || end < start {
				return "", false
			}
			return s[start : end+1], true
		} else {
			return "", false
		}
	}

	afterStart := s[start+len(startMarker):]
	end := strings.Index(afterStart, endMarker)
	if end == -1 {
		return "", false
	}
	return strings.TrimSpace(afterStart[:end]), true
}

func (g *Client) buildPromptForSense(word *domain.Word, sense *domain.Sense, count int) string {
	schema := `
	--- OUTPUT SCHEMA ---
	{
		"dialogues": [
		  {
			"voice_config": [
			  { "speaker_alias": "SpeakerA", "speaker_id": "Achernar" },
			  { "speaker_alias": "SpeakerB", "speaker_id": "Zubenelgenubi" }
			],
			"dialogue": [
			  { 
				"speaker": "SpeakerA", 
				"text": "...", 
				"translation": "...",
				"tts_prompt": "..." 
			  }
			]
		  }
		]
	}
	`

	ttsGuidelines := `
	--- TTS PROMPTING GUIDELINES ---
	The 'tts_prompt' is crucial for the voice actor AI.
Style Prompt The primary driver of the overall emotional tone and delivery. The prompt sets the context for the entire speech segment.
Example: You are an AI assistant speaking in a friendly and helpful tone.
Example: Narrate this in the calm, authoritative tone of a nature documentary narrator.
Text Content The semantic meaning of the words you are synthesizing. An evocative phrase that is emotionally consistent with the style prompt will produce much more reliable results than neutral text.
	`

	var complexityGuidelines string
	switch word.Level.String() {
	case "A1":
		complexityGuidelines = `
		--- CEFR A1 (Beginner) CONSTRAINTS ---
		- Use SHORT, SIMPLE sentences (max 6-8 words).
		- Use only high-frequency vocab.
		- Avoid idioms.
		- Keep grammar basic (Present Simple, Past Simple, basic Future).
		`
	case "A2":
		complexityGuidelines = `
		--- CEFR A2 (Elementary) CONSTRAINTS ---
		- Sentences can be slightly longer (connected with 'and', 'but').
		- Use common phrases and expressions.
		- Grammar can include Present Perfect or continuous forms if common.
		`
	case "B1":
		complexityGuidelines = `
		--- CEFR B1 (Intermediate) CONSTRAINTS ---
		- Natural, flowing speech.
		- Can use dependent clauses (because, if, when).
		- Can use common phrasal verbs and idioms.
		`
	}

	task := fmt.Sprintf(`
	You are an expert linguistic scriptwriter for the English learning app.
	
	--- OBJECTIVE ---
	Generate %d distinct, natural, and engaging mini-dialogues to demonstrate the usage of a specific word.
	
	TARGET WORD: "%s" (%s)
	TARGET SENSE: "%s"
	
	--- QUALITY & TRANSLATION RULES (CRITICAL) ---
	1. **IDIOMATIC TRANSLATION**: The Ukrainian translation MUST be natural and context-aware. 
	   - DO NOT translate literally if it sounds weird. 
	   - Example: For "Keep the change", do NOT say "Тримай здачу", say "Решти не треба" (if appropriate) or "Залиш решту собі".
	   - Example: For "I keep my books here", "Я тримаю..." is okay, but "Я зберігаю..." might be better depending on context.
	   - **MATCH THE SENSE**: Ensure the Ukrainian word matches the specific *definition* provided above, not just the most common meaning.
	
	2. **SCENARIO VARIETY**:
	   - Do NOT just create generic "I like X / I have X" sentences. 
	   - Create vivid, specific micro-scenarios (e.g., losing keys, a romantic compliment, a boss giving orders, a child asking for candy).
	   - Ensure speaker B has a personality. They shouldn't just say "Yes" or "That is good."

	3. **FORMAT**:
	   - Each dialogue generally has 2 turns (A -> B) or 3 turns max for this specific task ensuring the target word is the focus. 
	   - The target word MUST be used in the specific sense provided.
	`, count, word.Text, word.PartOfSpeech, sense.Definition)

	var sb strings.Builder
	sb.WriteString("ROLE: You are FlowlishAI, the best English teacher in the world.\n\n")
	sb.WriteString(schema)
	sb.WriteString("\n\n")
	sb.WriteString(task)
	sb.WriteString("\n\n")
	sb.WriteString(complexityGuidelines)
	sb.WriteString("\n\n")
	sb.WriteString(ttsGuidelines)

	return sb.String()
}

func (g *Client) buildClassificationPrompt(word string, pos string, senses []string) string {
	var sb strings.Builder

	sb.WriteString("ROLE: You are a Lead Linguist for a 'Deep Immersion' English app (Flowlish).\n")
	sb.WriteString(fmt.Sprintf("TASK: Analyze the WordNet definitions below for the word '%s' (%s) and select the MOST FREQUENT and ESSENTIAL meanings for fluency.\n\n", word, pos))

	sb.WriteString("--- RAW WORDNET DEFINITIONS ---\n")
	for i, definition := range senses {
		sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, definition))
	}
	sb.WriteString("---------------------------------\n\n")

	sb.WriteString("--- SELECTION & CLASSIFICATION STRATEGY ---\n")
	sb.WriteString("1. **Analyze Senses against CEFR Levels**: Assign A1, A2, or B1 ONLY if the sense fits the specific definition below. If a sense is too complex (B2+), IGNORE it.\n")
	sb.WriteString("2. **Core Meanings Only**: Even if a sense fits A1/A2, only include it if it is a COMMON, USEFUL definition for a learner.\n")
	sb.WriteString("3. **Merge Duplicates**: If definitions overlap, pick the clearest one.\n")
	sb.WriteString("4. **Ignore Irrelevant**: If a sense is archaic, rare, or very specific (and doesn't fit A1-B1), do NOT include it in the output.\n")

	sb.WriteString("\n--- OFFICIAL CEFR LEVEL DEFINITIONS ---\n")

	sb.WriteString("**A1 (Breakthrough)**:\n")
	sb.WriteString("- Can understand and use familiar everyday expressions and very basic phrases aimed at the satisfaction of needs of a concrete type.\n")
	sb.WriteString("- Can introduce him/herself and others and can ask and answer questions about personal details such as where he/she lives, people he/she knows and things he/she has.\n")
	sb.WriteString("- Can interact in a simple way provided the other person talks slowly and clearly and is prepared to help.\n\n")

	sb.WriteString("**A2 (Waystage)**:\n")
	sb.WriteString("- Can understand sentences and frequently used expressions related to areas of most immediate relevance (e.g. very basic personal and family information, shopping, local geography, employment).\n")
	sb.WriteString("- Can communicate in simple and routine tasks requiring a simple and direct exchange of information on familiar and routine matters.\n")
	sb.WriteString("- Can describe in simple terms aspects of his/her background, immediate environment and matters in areas of immediate need.\n\n")

	sb.WriteString("**B1 (Threshold)**:\n")
	sb.WriteString("- Can understand the main points of clear standard input on familiar matters regularly encountered in work, school, leisure, etc.\n")
	sb.WriteString("- Can deal with most situations likely to arise whilst travelling in an area where the language is spoken.\n")
	sb.WriteString("- Can produce simple connected text on topics which are familiar or of personal interest.\n")
	sb.WriteString("- Can describe experiences and events, dreams, hopes & ambitions and briefly give reasons and explanations for opinions and plans.\n")

	sb.WriteString("\n--- OUTPUT FORMAT (JSON ONLY) ---\n")
	sb.WriteString("Return a single JSON array. If NO definitions are suitable, return an empty array [].\n")
	sb.WriteString("Example structure:\n")
	sb.WriteString("```json\n")
	sb.WriteString(`[
  {
    "level": "A1",
    "word": "` + word + `",
    "part_of_speech": "` + pos + `",
    "senses": [
      { "definition": "The most common, primary definition." }
    ]
  },
  {
    "level": "A2",
    "word": "` + word + `",
    "part_of_speech": "` + pos + `",
    "senses": [
      { "definition": "A very common secondary meaning." }
    ]
  }
]`)
	sb.WriteString("\n```\n")

	return sb.String()
}

// GenerateDialogue asks the model for a single extended (6-8 turn) dialogue illustrating word in the given sense.
func (g *Client) GenerateDialogue(ctx context.Context, word *domain.Word, sense *domain.Sense) (domain.GeneratedContent, error) {
	prompt := g.buildDialoguePrompt(word, sense)
	slog.Debug("--- LONG PROMPT SENT ---", "word", word.Text, "prompt_snippet", prompt[:100])

	body, err := g.sendAndRead(ctx, prompt, word.Text, "long_dialogue_generation")
	if err != nil {
		return domain.GeneratedContent{}, err
	}

	var outer struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &outer); err != nil {
		return domain.GeneratedContent{}, fmt.Errorf("unmarshal outer: %w", err)
	}
	if len(outer.Choices) == 0 {
		return domain.GeneratedContent{}, errors.New("no choices in AI response")
	}

	innerContent := outer.Choices[0].Message.Content
	cleanedJson, found := extractJSONBlock(innerContent)
	if !found {
		cleanedJson = innerContent
	}

	var result domain.GeneratedContent
	if err := json.Unmarshal([]byte(cleanedJson), &result); err != nil {
		slog.Error("Failed to unmarshal long dialogue JSON", "json", cleanedJson, "error", err)
		return domain.GeneratedContent{}, err
	}

	result.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	return result, nil
}

func (g *Client) buildDialoguePrompt(word *domain.Word, sense *domain.Sense) string {
	return fmt.Sprintf(`You are an expert scriptwriter for advanced language learners.
Your task is to write **ONE single, extended, and highly natural dialogue** demonstrating the word "%s" (%s) in the sense: "%s".

**CRITICAL RULES:**
1. **Length**: The dialogue MUST have **6 to 8 turns** (A->B->A->B->A->B...). Do NOT stop at 2 lines. Make it a conversation, not just a Q&A.
2. **Naturalness**: Use fillers, reactions, and follow-up questions. It should sound like two real friends talking.
3. **No Names**: DO NOT use proper names like "Anna" or "Mark" in the text/translation. Use pronouns or generic references.
4. **Usage**: The target word "%s" must be used naturally in the context of the definition provided.

**JSON SCHEMA (Strictly Output This):**
`+"```json"+`
{
  "voice_config": [
    { "speaker_alias": "SpeakerA", "speaker_id": "Achernar" },
    { "speaker_alias": "SpeakerB", "speaker_id": "Zubenelgenubi" }
  ],
  "dialogue": [
    { "speaker": "SpeakerA", "text": "...", "translation": "..." },
    { "speaker": "SpeakerB", "text": "...", "translation": "..." },
    { "speaker": "SpeakerA", "text": "...", "translation": "..." },
    { "speaker": "SpeakerB", "text": "...", "translation": "..." },
    { "speaker": "SpeakerA", "text": "...", "translation": "..." },
    { "speaker": "SpeakerB", "text": "...", "translation": "..." }
  ]
}
`+"```"+`
`, word.Text, word.PartOfSpeech, sense.Definition, word.Text)
}
