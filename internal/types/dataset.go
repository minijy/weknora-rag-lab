package types

// QAPair represents a complete QA example with question, related passages and answer
type QAPair struct {
	QID      int      // Question ID
	Question string   // Question text
	PIDs     []int    // Related passage IDs
	Passages []string // Passage texts
	AID      int      // Answer ID
	Answer   string   // Answer text
}

// EvaluationDataset contains an immutable corpus and its question annotations.
type EvaluationDataset struct {
	Corpus    []string             `json:"corpus"`
	Questions []EvaluationQuestion `json:"questions"`
}

type EvaluationQuestion struct {
	Question   string `json:"question"`
	Answer     string `json:"answer"`
	PassageIDs []int  `json:"passage_ids"`
}
