package dataset

import "context"

// Store defines the persistence interface for datasets.
type Store interface {
	// Dataset CRUD
	Create(ctx context.Context, ds *Dataset) error
	FindByID(ctx context.Context, id int) (*Dataset, error)
	UpdateMetadata(ctx context.Context, id int, metadata map[string]any) error
	UpdateStatus(ctx context.Context, id int, status string) error
	FindByName(ctx context.Context, name string) (*Dataset, error)
	Find(ctx context.Context, filter Filter) ([]*Dataset, error)

	// Delete deletes a dataset and its associated file records.
	Delete(ctx context.Context, id int) error

	// File records
	AddFileRecord(ctx context.Context, f *File) error
	BatchAddFileRecords(ctx context.Context, files []*File) error
	ListFiles(ctx context.Context, datasetID int) ([]*File, error)
	CountFiles(ctx context.Context, datasetID int) (int, error)
}
