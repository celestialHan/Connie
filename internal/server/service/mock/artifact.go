package mock

import (
	"database/sql"
	"io"
	"os"

	mockdal "connie/internal/server/dal/mock"
	"connie/internal/server/model"
)

type ArtifactStore interface {
	Stage(reader io.Reader, expected model.Artifact) (string, error)
	Publish(tx *sql.Tx, taskID, id string, artifact *model.Artifact, key string) (bool, error)
	Remove(key string)
	OpenVerified(artifact *model.Artifact) (*os.File, error)
	PublishSeed(tx *sql.Tx, taskID, id string, input model.Seed) error
}

func (s *Service) Artifact(tx *sql.Tx, taskID, artifactID, executor string, forUpload bool, fillLink func(task *Task)) (*model.Artifact, error) {
	task, err := s.OwnedTask(tx, taskID, executor)
	if err != nil {
		return nil, err
	}
	fillLink(task)
	if forUpload && !task.Eligible {
		return nil, model.NotReady
	}
	return mockdal.LoadArtifact(tx, taskID, artifactID)
}

func (s *Service) OpenArtifact(a *model.Artifact) (*os.File, error) {
	return s.Artifacts.OpenVerified(a)
}

func (s *Service) StageArtifact(r io.Reader, a model.Artifact) (string, error) {
	return s.Artifacts.Stage(r, a)
}

func (s *Service) PublishArtifact(tx *sql.Tx, taskID, artifactID string, a *model.Artifact, key string) (bool, error) {
	return s.Artifacts.Publish(tx, taskID, artifactID, a, key)
}

func (s *Service) DiscardArtifact(key string) {
	s.Artifacts.Remove(key)
}
