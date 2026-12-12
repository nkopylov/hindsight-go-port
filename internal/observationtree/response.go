package observationtree

import (
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
)

// Response is the tree as the ObservationTreeFolder response model.
func Response(f *Folder) apiresp.ObservationTreeFolder {
	out := apiresp.ObservationTreeFolder{Path: f.Path, Name: f.Name, Title: f.Title, ObservationCount: f.ObservationCount,
		Folders: []apiresp.ObservationTreeFolder{}, Files: make([]apiresp.ObservationTreeFile, len(f.Files))}
	for _, sub := range f.Folders {
		out.Folders = append(out.Folders, Response(sub))
	}
	for i, file := range f.Files {
		obs := make([]apiresp.ObservationTreeObservation, len(file.Observations))
		for j, o := range file.Observations {
			obs[j] = apiresp.ObservationTreeObservation{ID: o.ID, Text: o.Text, ProofCount: o.ProofCount,
				OccurredStart: pydanticTime(o.OccurredStart), OccurredEnd: pydanticTime(o.OccurredEnd),
				MentionedAt: pydanticTime(o.MentionedAt), UpdatedAt: pydanticTime(o.UpdatedAt), Tags: orEmpty(o.Tags)}
		}
		out.Files[i] = apiresp.ObservationTreeFile{Path: file.Path, Name: file.Name, Kind: apiresp.ObservationTreeFileKind(file.Kind),
			Title: file.Title, ObservationCount: file.ObservationCount, About: file.About, Related: file.Related,
			Observations: obs, Content: file.Content}
	}
	return out
}

func pydanticTime(t *time.Time) *apiresp.PydanticTime {
	if t == nil {
		return nil
	}
	return &apiresp.PydanticTime{Time: *t}
}
