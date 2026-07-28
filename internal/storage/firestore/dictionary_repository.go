package firestore

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"flowlishapi/internal/core/domain"
	"flowlishapi/internal/core/ports"
	"flowlishapi/internal/utils"

	"cloud.google.com/go/firestore"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type DictionaryRepository struct {
	client *firestore.Client
}

// NewDictionaryRepository wraps a Firestore client as a DictionaryRepository.
func NewDictionaryRepository(ctx context.Context, client *firestore.Client) (ports.DictionaryRepository, error) {
	if client == nil {
		return nil, fmt.Errorf("firestore client cannot be nil")
	}
	return &DictionaryRepository{
		client: client,
	}, nil
}

func (r *DictionaryRepository) GetWordsByLevel(ctx context.Context, level string) ([]*domain.Word, error) {
	slog.Info("Fetching words from Firestore", "level", level)
	iter := r.client.Collection(level).Documents(ctx)
	var words []*domain.Word
	docCount := 0

	for {
		doc, err := iter.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read from firestore for level %s: %w", level, err)
		}
		docCount++

		word, err := r.docToDomainWord(doc)
		if err != nil {
			slog.Warn("Failed to map firestore document", "doc_id", doc.Ref.ID, "level", level, "error", err)
			continue
		}
		words = append(words, word)
	}

	slog.Info("Successfully fetched words from Firestore", "level", level, "documents_retrieved", docCount)
	return words, nil
}

type firestoreWord struct {
	Word         string           `firestore:"word"`
	PartOfSpeech string           `firestore:"part_of_speech"`
	Level        string           `firestore:"level"`
	Senses       []firestoreSense `firestore:"senses"`
}

type firestoreSense struct {
	Definition        string                    `firestore:"definition"`
	GeneratedContents []domain.GeneratedContent `firestore:"generated_contents,omitempty"`
}

func (r *DictionaryRepository) docToDomainWord(doc *firestore.DocumentSnapshot) (*domain.Word, error) {
	var fsDoc firestoreWord
	if err := doc.DataTo(&fsDoc); err != nil {
		return nil, fmt.Errorf("failed to map firestore document %s: %w", doc.Ref.ID, err)
	}

	pos, err := domain.ParsePartOfSpeech(fsDoc.PartOfSpeech)
	if err != nil {
		return nil, fmt.Errorf("invalid part_of_speech %s in doc %s", fsDoc.PartOfSpeech, doc.Ref.ID)
	}

	collectionID := doc.Ref.Parent.ID
	level, err := domain.ParseLevel(collectionID)
	if err != nil {
		return nil, fmt.Errorf("invalid level (from collection name) %s in doc %s", collectionID, doc.Ref.ID)
	}

	word := &domain.Word{
		DocID:        doc.Ref.ID,
		Text:         fsDoc.Word,
		PartOfSpeech: pos,
		Level:        level,
	}

	word.Senses = make([]domain.Sense, len(fsDoc.Senses))
	for i, fsSense := range fsDoc.Senses {
		word.Senses[i] = domain.Sense{
			Definition:        fsSense.Definition,
			GeneratedContents: fsSense.GeneratedContents,
			Hash:              utils.GenerateHash(fsSense.Definition),
		}
	}

	return word, nil
}

func (r *DictionaryRepository) GetWordByDocID(ctx context.Context, level string, docID string) (*domain.Word, error) {
	collectionName := level
	docRef := r.client.Collection(collectionName).Doc(docID)

	doc, err := docRef.Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, fmt.Errorf("word document not found in collection %s, docID %s: %w", collectionName, docID, err)
		}
		return nil, fmt.Errorf("failed to get word document %s: %w", docID, err)
	}

	word, err := r.docToDomainWord(doc)
	if err != nil {
		return nil, fmt.Errorf("failed to parse domain word for doc %s: %w", docID, err)
	}

	return word, nil
}

func (r *DictionaryRepository) UpdateSenseDialogues(ctx context.Context, level string, docID string, senseHash string, dialogues []domain.GeneratedContent) error {
	collectionName := level
	docRef := r.client.Collection(collectionName).Doc(docID)

	err := r.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		doc, err := tx.Get(docRef)
		if err != nil {
			return fmt.Errorf("failed to get word doc %s for update: %w", docID, err)
		}

		var fsDoc firestoreWord
		if err := doc.DataTo(&fsDoc); err != nil {
			return fmt.Errorf("failed to parse firestoreWord %s: %w", docID, err)
		}

		found := false
		for i, sense := range fsDoc.Senses {
			hash := utils.GenerateHash(sense.Definition)

			if hash == senseHash {
				fsDoc.Senses[i].GeneratedContents = dialogues
				found = true
				break
			}
		}

		if !found {
			return fmt.Errorf("could not find sense with hash %s in doc %s", senseHash, docID)
		}

		// Firestore has no partial array update, so the whole document is rewritten with the updated Senses slice.
		return tx.Set(docRef, fsDoc)
	})

	if err != nil {
		return fmt.Errorf("transaction failed for UpdateSenseDialogues (docID: %s, hash: %s): %w", docID, senseHash, err)
	}

	slog.Debug("Successfully updated sense with new dialogues", "doc_id", docID, "hash", senseHash, "dialogue_count", len(dialogues))
	return nil
}

const (
	startupTimeout = 15 * time.Second
)

// NewFirestoreClient creates a Firestore client for the given database, shared by all binaries.
func NewFirestoreClient(ctx context.Context, dbName string, env string, credentialsFile string) (*firestore.Client, error) {

	startupCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()

	var clientOpts []option.ClientOption
	if env == "local" && credentialsFile != "" {
		clientOpts = append(clientOpts, option.WithCredentialsFile(credentialsFile))
	}

	client, err := firestore.NewClientWithDatabase(startupCtx, "flowlish-465900", dbName, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create firestore client for db %s: %w", dbName, err)
	}
	return client, nil
}
