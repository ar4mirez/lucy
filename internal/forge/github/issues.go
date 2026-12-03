package github

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
)

const closingIssuesQuery = `query ClosedIssues($owner: String!, $repo: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      id
      mergeCommit { oid }
      closingIssuesReferences(first: 50, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          number
          repository { nameWithOwner }
          timelineItems(last: 1, itemTypes: [CLOSED_EVENT]) {
            nodes {
              ... on ClosedEvent {
                closer {
                  ... on PullRequest { id }
                  ... on Commit { oid }
                }
              }
            }
          }
        }
      }
    }
  }
}`

// ClosedIssues reports issues in this repository whose last close came from the pull request
// or its merge commit.
func (c *Client) ClosedIssues(ctx context.Context, name string, number int) ([]int, error) {
	if number <= 0 {
		return nil, errors.New("github forge: invalid pull request number")
	}
	r, err := c.repository(name)
	if err != nil {
		return nil, err
	}
	var issues []int
	var cursor string
	for range maxPages {
		page, err := r.closedIssuePage(ctx, number, cursor)
		if err != nil {
			return nil, err
		}
		for _, issue := range page.References.Nodes {
			if issue.Number <= 0 || issue.Repository.NameWithOwner == "" {
				return nil, errors.New("github forge: a closing issue reference is incomplete")
			}
			if !strings.EqualFold(issue.Repository.NameWithOwner, r.owner+"/"+r.name) {
				continue
			}
			if issue.Timeline.Nodes == nil || len(issue.Timeline.Nodes) > 1 {
				return nil, errors.New("github forge: a closing issue timeline is incomplete")
			}
			for _, event := range issue.Timeline.Nodes {
				if event.Closer.ID == page.ID || (page.MergeCommit.OID != "" && event.Closer.OID == page.MergeCommit.OID) {
					issues = append(issues, issue.Number)
				}
			}
		}
		info := page.References.PageInfo
		if !info.HasNextPage {
			slices.Sort(issues)
			return slices.Compact(issues), nil
		}
		if info.EndCursor == "" || info.EndCursor == cursor {
			return nil, errors.New("github forge: the closing issue page did not advance")
		}
		cursor = info.EndCursor
	}
	return nil, errors.New("github forge: the closing issues have too many pages")
}

type closingPull struct {
	ID          string `json:"id"`
	MergeCommit struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
	References *struct {
		PageInfo *struct {
			HasNextPage bool   `json:"hasNextPage"`
			EndCursor   string `json:"endCursor"`
		} `json:"pageInfo"`
		Nodes []struct {
			Number     int `json:"number"`
			Repository struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"repository"`
			Timeline struct {
				Nodes []struct {
					Closer struct {
						ID  string `json:"id"`
						OID string `json:"oid"`
					} `json:"closer"`
				} `json:"nodes"`
			} `json:"timelineItems"`
		} `json:"nodes"`
	} `json:"closingIssuesReferences"`
}

func (r repository) closedIssuePage(ctx context.Context, number int, cursor string) (*closingPull, error) {
	variables := map[string]any{"owner": r.owner, "repo": r.name, "number": number}
	if cursor != "" {
		variables["after"] = cursor
	}
	payload := struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}{closingIssuesQuery, variables}
	reply, err := r.read(ctx, call{method: http.MethodPost, path: "/graphql", body: payload})
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Errors []struct{} `json:"errors"`
		Data   struct {
			Repository struct {
				Pull *closingPull `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := decode(reply.body, &envelope); err != nil {
		return nil, err
	}
	p := envelope.Data.Repository.Pull
	if len(envelope.Errors) != 0 || p == nil || p.ID == "" || p.References == nil ||
		p.References.PageInfo == nil || p.References.Nodes == nil {
		return nil, errors.New("github forge: the closing issue query did not return a complete result")
	}
	return p, nil
}
