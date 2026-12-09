// This file clones and converts Story summary and question structures between
// canonical designeval values and generated Goa transport types.
package controlplane

import (
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
)

// cloneNonEmptySlice returns a shallow copy of s, normalizing empty slices to nil.
func cloneNonEmptySlice[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	return slices.Clone(s)
}

// cloneStorySummaries returns a deep copy of stories, normalizing empty slices to nil.
func cloneStorySummaries(stories []designeval.StorySummary) []designeval.StorySummary {
	if len(stories) == 0 {
		return nil
	}
	out := make([]designeval.StorySummary, len(stories))
	for i, s := range stories {
		out[i] = designeval.StorySummary{
			Name:        s.Name,
			Description: s.Description,
			Actors:      cloneNonEmptySlice(s.Actors),
		}
		if len(s.Flows) > 0 {
			flows := make([]designeval.StoryFlow, len(s.Flows))
			for j, f := range s.Flows {
				flows[j] = designeval.StoryFlow{
					Key:         f.Key,
					Title:       f.Title,
					Description: f.Description,
					Complete:    f.Complete,
					Questions:   cloneStoryQuestions(f.Questions),
					ExampleIDs:  cloneNonEmptySlice(f.ExampleIDs),
				}
				if len(f.Steps) > 0 {
					steps := make([]designeval.StoryStep, len(f.Steps))
					for k, st := range f.Steps {
						steps[k] = designeval.StoryStep{
							Key:         st.Key,
							ActorKey:    st.ActorKey,
							Summary:     st.Summary,
							Description: st.Description,
							Kind:        st.Kind,
							Questions:   cloneStoryQuestions(st.Questions),
						}
					}
					flows[j].Steps = steps
				}
			}
			out[i].Flows = flows
		}
	}
	return out
}

// cloneStoryQuestions returns a deep copy of questions, normalizing empty slices to nil.
func cloneStoryQuestions(questions []designeval.StoryQuestion) []designeval.StoryQuestion {
	if len(questions) == 0 {
		return nil
	}
	out := make([]designeval.StoryQuestion, len(questions))
	for i, q := range questions {
		out[i] = designeval.StoryQuestion{
			Key:         q.Key,
			Prompt:      q.Prompt,
			Description: q.Description,
			Options:     cloneNonEmptySlice(q.Options),
		}
	}
	return out
}

// storySummaryItemsOrNil returns storySummaryItems(stories) when stories is
// non-empty, or nil so ChangeCard omits stories when none were adopted.
func storySummaryItemsOrNil(stories []designeval.StorySummary) []*genhighbay.StorySummary {
	if len(stories) == 0 {
		return nil
	}
	return storySummaryItems(stories)
}

// canonicalStorySummariesFromItems converts generated transport Story items
// into canonical designeval.StorySummary values, normalizing empty slices to nil.
func canonicalStorySummariesFromItems(items []*genhighbay.StorySummary) []designeval.StorySummary {
	if len(items) == 0 {
		return nil
	}
	out := make([]designeval.StorySummary, 0, len(items))
	for _, s := range items {
		if s == nil {
			continue
		}
		var actors []designeval.StoryActor
		if len(s.Actors) > 0 {
			actors = make([]designeval.StoryActor, 0, len(s.Actors))
			for _, a := range s.Actors {
				if a == nil {
					continue
				}
				actors = append(actors, designeval.StoryActor{
					Key:         a.Key,
					Title:       a.Title,
					Description: derefString(a.Description),
				})
			}
			if len(actors) == 0 {
				actors = nil
			}
		}
		var flows []designeval.StoryFlow
		if len(s.Flows) > 0 {
			flows = make([]designeval.StoryFlow, 0, len(s.Flows))
			for _, f := range s.Flows {
				if f == nil {
					continue
				}
				var steps []designeval.StoryStep
				if len(f.Steps) > 0 {
					steps = make([]designeval.StoryStep, 0, len(f.Steps))
					for _, st := range f.Steps {
						if st == nil {
							continue
						}
						steps = append(steps, designeval.StoryStep{
							Key:         st.Key,
							ActorKey:    st.ActorKey,
							Summary:     st.Summary,
							Description: derefString(st.Description),
							Kind:        st.Kind,
							Questions:   canonicalStoryQuestionsFromItems(st.Questions),
						})
					}
					if len(steps) == 0 {
						steps = nil
					}
				}
				flows = append(flows, designeval.StoryFlow{
					Key:         f.Key,
					Title:       f.Title,
					Description: derefString(f.Description),
					Complete:    f.Complete,
					Steps:       steps,
					Questions:   canonicalStoryQuestionsFromItems(f.Questions),
				})
			}
			if len(flows) == 0 {
				flows = nil
			}
		}
		out = append(out, designeval.StorySummary{
			Name:        s.Name,
			Description: derefString(s.Description),
			Actors:      actors,
			Flows:       flows,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// canonicalStoryQuestionsFromItems converts generated transport Story question
// items into canonical designeval.StoryQuestion values.
func canonicalStoryQuestionsFromItems(items []*genhighbay.StoryQuestion) []designeval.StoryQuestion {
	if len(items) == 0 {
		return nil
	}
	out := make([]designeval.StoryQuestion, 0, len(items))
	for _, q := range items {
		if q == nil {
			continue
		}
		var options []string
		if len(q.Options) > 0 {
			options = slices.Clone(q.Options)
		}
		out = append(out, designeval.StoryQuestion{
			Key:         q.Key,
			Prompt:      q.Prompt,
			Description: derefString(q.Description),
			Options:     options,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// derefString returns *s when s is non-nil or "".
func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// storySummaryItems converts canonical Story summaries into generated transport items.
func storySummaryItems(stories []designeval.StorySummary) []*genhighbay.StorySummary {
	out := make([]*genhighbay.StorySummary, len(stories))
	for i, s := range stories {
		actors := make([]*genhighbay.StoryActor, len(s.Actors))
		for j, a := range s.Actors {
			actors[j] = &genhighbay.StoryActor{
				Key:         a.Key,
				Title:       a.Title,
				Description: optionalString(a.Description),
			}
		}
		flows := make([]*genhighbay.StoryFlow, len(s.Flows))
		for j, f := range s.Flows {
			steps := make([]*genhighbay.StoryStep, len(f.Steps))
			for k, st := range f.Steps {
				steps[k] = &genhighbay.StoryStep{
					Key:         st.Key,
					ActorKey:    st.ActorKey,
					Summary:     st.Summary,
					Description: optionalString(st.Description),
					Kind:        st.Kind,
					Questions:   storyQuestionItems(st.Questions),
				}
			}
			flows[j] = &genhighbay.StoryFlow{
				Key:         f.Key,
				Title:       f.Title,
				Description: optionalString(f.Description),
				Complete:    f.Complete,
				Steps:       steps,
				Questions:   storyQuestionItems(f.Questions),
			}
		}
		out[i] = &genhighbay.StorySummary{
			Name:        s.Name,
			Description: optionalString(s.Description),
			Actors:      actors,
			Flows:       flows,
		}
	}
	return out
}

// storyQuestionItems converts canonical Story questions into generated transport items.
func storyQuestionItems(questions []designeval.StoryQuestion) []*genhighbay.StoryQuestion {
	out := make([]*genhighbay.StoryQuestion, len(questions))
	for i, q := range questions {
		options := slices.Clone(q.Options)
		if options == nil {
			options = []string{}
		}
		out[i] = &genhighbay.StoryQuestion{
			Key:         q.Key,
			Prompt:      q.Prompt,
			Description: optionalString(q.Description),
			Options:     options,
		}
	}
	return out
}

// optionalString returns nil when s is empty or a pointer to a copy of s.
func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
