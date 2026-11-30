package mongo

import (
	"errors"
	"tracker-server/internal/domain/entity"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	batchesCollection      = "batches"
	batchPresetsCollection = "batch_presets"
)

// SaveBatch inserts the batch or replaces the stored one.
func (s *Storage) SaveBatch(batch entity.Batch) error {
	coll := s.Client.Database(dbName).Collection(batchesCollection)
	_, err := coll.ReplaceOne(
		s.Context,
		bson.M{"_id": batch.ID},
		batch,
		options.Replace().SetUpsert(true),
	)
	return err
}

// GetActiveBatch returns the newest running or paused batch; found is false when there is none.
func (s *Storage) GetActiveBatch() (batch entity.Batch, found bool, err error) {
	coll := s.Client.Database(dbName).Collection(batchesCollection)
	err = coll.FindOne(
		s.Context,
		bson.M{"state": bson.M{"$in": []string{entity.BatchRunning, entity.BatchPaused}}},
		options.FindOne().SetSort(bson.D{{Key: "started_at", Value: -1}}),
	).Decode(&batch)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return entity.Batch{}, false, nil
	}
	if err != nil {
		return entity.Batch{}, false, err
	}
	return batch, true, nil
}

// ListBatchPresets returns the presets sorted by name; none is an empty slice.
func (s *Storage) ListBatchPresets() ([]entity.BatchPreset, error) {
	coll := s.Client.Database(dbName).Collection(batchPresetsCollection)
	cursor, err := coll.Find(s.Context, bson.M{}, options.Find().SetSort(bson.D{{Key: "name", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(s.Context)

	presets := []entity.BatchPreset{}
	if err := cursor.All(s.Context, &presets); err != nil {
		return nil, err
	}
	return presets, nil
}

// GetBatchPreset returns the preset by name; found is false when there is none.
func (s *Storage) GetBatchPreset(name string) (preset entity.BatchPreset, found bool, err error) {
	coll := s.Client.Database(dbName).Collection(batchPresetsCollection)
	err = coll.FindOne(s.Context, bson.M{"name": name}).Decode(&preset)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return entity.BatchPreset{}, false, nil
	}
	if err != nil {
		return entity.BatchPreset{}, false, err
	}
	return preset, true, nil
}

// SaveBatchPreset inserts the preset or replaces the one with the same name.
func (s *Storage) SaveBatchPreset(preset entity.BatchPreset) error {
	coll := s.Client.Database(dbName).Collection(batchPresetsCollection)
	_, err := coll.ReplaceOne(
		s.Context,
		bson.M{"name": preset.Name},
		preset,
		options.Replace().SetUpsert(true),
	)
	return err
}

// DeleteBatchPreset deletes the preset by name; false when nothing was deleted.
func (s *Storage) DeleteBatchPreset(name string) (bool, error) {
	coll := s.Client.Database(dbName).Collection(batchPresetsCollection)
	res, err := coll.DeleteOne(s.Context, bson.M{"name": name})
	if err != nil {
		return false, err
	}
	return res.DeletedCount > 0, nil
}
