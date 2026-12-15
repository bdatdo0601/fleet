package slackerplugin

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// SlackUserProfile holds normalized user identity fields returned by Slack users.info / users.list.
type SlackUserProfile struct {
	ID          string
	Username    string
	DisplayName string
	RealName    string
	IsBot       bool
}

// SlackChannelDetails holds metadata returned by Slack conversations.info.
type SlackChannelDetails struct {
	ID        string
	Name      string
	IsPrivate bool
	IsIM      bool
	IsMPIM    bool
	IsGroup   bool
	IsChannel bool
	User      string
	LastRead  string
}

// ListUserChannels returns channels accessible to userToken via `users.conversations`.
func (c *SlackClient) ListUserChannels(ctx context.Context, userToken string, limit int) ([]SlackChannelInfo, error) {
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 500)
	var out []SlackChannelInfo
	cursor := ""
	for range 5 {
		pageLimit := min(limit-len(out), 200)
		if pageLimit <= 0 {
			break
		}
		q := url.Values{
			"types":            {"public_channel,private_channel"},
			"exclude_archived": {"true"},
			"limit":            {strconv.Itoa(pageLimit)},
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Channels         []SlackChannelInfo `json:"channels"`
			ResponseMetadata struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.doAPI(ctx, http.MethodGet, "/users.conversations?"+q.Encode(), userToken, &res); err != nil {
			return nil, err
		}
		out = append(out, res.Channels...)
		cursor = strings.TrimSpace(res.ResponseMetadata.NextCursor)
		if cursor == "" || len(out) >= limit {
			break
		}
	}
	return out, nil
}

// FetchChannelDetails fetches Slack channel metadata via `conversations.info`.
func (c *SlackClient) FetchChannelDetails(ctx context.Context, userToken, channelID string) (SlackChannelDetails, error) {
	if strings.TrimSpace(channelID) == "" {
		return SlackChannelDetails{}, nil
	}
	var res struct {
		Channel struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			IsPrivate bool   `json:"is_private"`
			IsIM      bool   `json:"is_im"`
			IsMPIM    bool   `json:"is_mpim"`
			IsGroup   bool   `json:"is_group"`
			IsChannel bool   `json:"is_channel"`
			User      string `json:"user"`
			LastRead  string `json:"last_read"`
		} `json:"channel"`
	}
	q := url.Values{"channel": {channelID}}
	if err := c.doAPI(ctx, http.MethodGet, "/conversations.info?"+q.Encode(), userToken, &res); err != nil {
		return SlackChannelDetails{}, err
	}
	return SlackChannelDetails{
		ID:        cmp.Or(res.Channel.ID, channelID),
		Name:      res.Channel.Name,
		IsPrivate: res.Channel.IsPrivate,
		IsIM:      res.Channel.IsIM,
		IsMPIM:    res.Channel.IsMPIM,
		IsGroup:   res.Channel.IsGroup,
		IsChannel: res.Channel.IsChannel,
		User:      res.Channel.User,
		LastRead:  res.Channel.LastRead,
	}, nil
}

func (c *SlackClient) fetchChannelInfo(ctx context.Context, userToken, channelID string) (name, lastRead string) {
	d, err := c.FetchChannelDetails(ctx, userToken, channelID)
	if err != nil {
		return "", ""
	}
	return d.Name, d.LastRead
}

// FetchUserProfile fetches a Slack user profile via `users.info`.
func (c *SlackClient) FetchUserProfile(ctx context.Context, userToken, userID string) (SlackUserProfile, error) {
	if strings.TrimSpace(userID) == "" {
		return SlackUserProfile{}, nil
	}
	var res struct {
		User struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			IsBot   bool   `json:"is_bot"`
			Profile struct {
				DisplayName string `json:"display_name"`
				RealName    string `json:"real_name"`
			} `json:"profile"`
		} `json:"user"`
	}
	q := url.Values{"user": {userID}}
	if err := c.doAPI(ctx, http.MethodGet, "/users.info?"+q.Encode(), userToken, &res); err != nil {
		return SlackUserProfile{}, err
	}
	return SlackUserProfile{
		ID:          cmp.Or(res.User.ID, userID),
		Username:    res.User.Name,
		DisplayName: res.User.Profile.DisplayName,
		RealName:    res.User.Profile.RealName,
		IsBot:       res.User.IsBot,
	}, nil
}

// ListUsers fetches workspace members via `users.list` up to limit entries.
func (c *SlackClient) ListUsers(ctx context.Context, userToken string, limit int) ([]SlackUserProfile, error) {
	if limit <= 0 {
		limit = 200
	}
	limit = min(limit, 1000)
	var out []SlackUserProfile
	cursor := ""
	for range 5 {
		pageLimit := min(limit-len(out), 200)
		if pageLimit <= 0 {
			break
		}
		q := url.Values{"limit": {strconv.Itoa(pageLimit)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Members []struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Deleted bool   `json:"deleted"`
				IsBot   bool   `json:"is_bot"`
				Profile struct {
					DisplayName string `json:"display_name"`
					RealName    string `json:"real_name"`
				} `json:"profile"`
			} `json:"members"`
			ResponseMetadata struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		if err := c.doAPI(ctx, http.MethodGet, "/users.list?"+q.Encode(), userToken, &res); err != nil {
			return nil, err
		}
		for _, m := range res.Members {
			if m.Deleted || m.ID == "" {
				continue
			}
			out = append(out, SlackUserProfile{
				ID:          m.ID,
				Username:    m.Name,
				DisplayName: m.Profile.DisplayName,
				RealName:    m.Profile.RealName,
				IsBot:       m.IsBot,
			})
		}
		cursor = strings.TrimSpace(res.ResponseMetadata.NextCursor)
		if cursor == "" || len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (c *SlackClient) fetchUserName(ctx context.Context, userToken, userID string) string {
	prof, err := c.FetchUserProfile(ctx, userToken, userID)
	if err != nil {
		return ""
	}
	return cmp.Or(prof.DisplayName, prof.RealName, prof.Username)
}
