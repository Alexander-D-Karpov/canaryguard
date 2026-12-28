package api

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/notifier/internal/channel"
	"go.akarpov.ru/canaryguard/notifier/internal/delivery"
	"go.akarpov.ru/canaryguard/notifier/internal/send"
)

const (
	defaultPage = 50
	maxPage     = 200
)

type Server struct {
	Channels   *channel.Store
	Deliveries *delivery.Store
	Send       func(context.Context, channel.Target, send.Message) (string, error)
}

func project(ctx context.Context, raw string) (string, error) {
	parsed, err := id.Parse("project", raw)
	if err != nil {
		return "", err
	}
	return parsed, auth.From(ctx).CheckProject(parsed)
}

func (s *Server) own(ctx context.Context, raw string) (channel.Channel, error) {
	channelID, err := id.Parse("channel", raw)
	if err != nil {
		return channel.Channel{}, err
	}
	c, err := s.Channels.Get(ctx, channelID)
	if err != nil {
		return channel.Channel{}, err
	}
	if auth.From(ctx).CheckProject(c.ProjectID) != nil {
		return channel.Channel{}, fmt.Errorf("channel %s: %w", channelID, errs.NotFound)
	}
	return c, nil
}

func (s *Server) CreateChannel(ctx context.Context, req *v1.CreateChannelRequest) (*v1.CreateChannelResponse, error) {
	projectID, err := project(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	c, err := s.Channels.Create(ctx, channel.Channel{
		ProjectID: projectID, Name: req.GetName(), Target: targetFromProto(req.GetTarget()), Threshold: req.GetFailureThreshold(),
	})
	if err != nil {
		return nil, err
	}
	return &v1.CreateChannelResponse{Channel: toProto(c)}, nil
}

func (s *Server) ListChannels(ctx context.Context, req *v1.ListChannelsRequest) (*v1.ListChannelsResponse, error) {
	projectID, err := project(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	list, err := s.Channels.List(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := &v1.ListChannelsResponse{}
	for _, c := range list {
		out.Channels = append(out.Channels, toProto(c))
	}
	return out, nil
}

func (s *Server) UpdateChannel(ctx context.Context, req *v1.UpdateChannelRequest) (*v1.UpdateChannelResponse, error) {
	c, err := s.own(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	c, err = s.Channels.Update(ctx, channel.Channel{
		ID: c.ID, Name: req.GetName(), Target: targetFromProto(req.GetTarget()), Threshold: req.GetFailureThreshold(), Enabled: req.GetEnabled(),
	})
	if err != nil {
		return nil, err
	}
	return &v1.UpdateChannelResponse{Channel: toProto(c)}, nil
}

func (s *Server) DeleteChannel(ctx context.Context, req *v1.DeleteChannelRequest) (*v1.DeleteChannelResponse, error) {
	c, err := s.own(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	return &v1.DeleteChannelResponse{}, s.Channels.Delete(ctx, c.ID)
}

func (s *Server) TestChannel(ctx context.Context, req *v1.TestChannelRequest) (*v1.TestChannelResponse, error) {
	c, err := s.own(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	detail, err := s.Send(ctx, c.Target, send.Message{ID: id.New(), Kind: send.Test, CreatedAt: time.Now(), ProjectID: c.ProjectID})
	if err != nil {
		return &v1.TestChannelResponse{Detail: err.Error()}, nil
	}
	return &v1.TestChannelResponse{Ok: true, Detail: detail}, nil
}

func (s *Server) ListDeliveries(ctx context.Context, req *v1.ListDeliveriesRequest) (*v1.ListDeliveriesResponse, error) {
	projectID, err := project(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	before := req.GetPageToken()
	if before != "" {
		if before, err = id.Parse("page", before); err != nil {
			return nil, fmt.Errorf("page_token is not valid: %w", errs.Invalid)
		}
	}
	size := int(req.GetPageSize())
	if size <= 0 {
		size = defaultPage
	}
	size = min(size, maxPage)
	list, err := s.Deliveries.List(ctx, projectID, before, size+1)
	if err != nil {
		return nil, err
	}
	out := &v1.ListDeliveriesResponse{}
	if len(list) > size {
		list = list[:size]
		out.NextPageToken = list[size-1].ID
	}
	for _, d := range list {
		p := &v1.Delivery{
			Id: d.ID, ChannelId: d.ChannelID, RunId: d.RunID, ScenarioId: d.ScenarioID, ScenarioName: d.Scenario,
			Kind:     v1.AlertKind(v1.AlertKind_value["ALERT_KIND_"+d.Kind]),
			Status:   v1.DeliveryStatus(v1.DeliveryStatus_value["DELIVERY_STATUS_"+d.Status]),
			Attempts: d.Attempts, LastError: d.LastError, CreatedAt: timestamppb.New(d.CreatedAt),
		}
		if p.GetStatus() == v1.DeliveryStatus_DELIVERY_STATUS_PENDING {
			p.NextAttemptAt = timestamppb.New(d.NextAttemptAt)
		}
		out.Deliveries = append(out.Deliveries, p)
	}
	return out, nil
}

func targetFromProto(t *v1.Target) channel.Target {
	switch k := t.GetKind().(type) {
	case *v1.Target_Telegram:
		return channel.Target{Kind: channel.Telegram, Address: k.Telegram.GetChatId(), Secret: k.Telegram.GetBotToken()}
	case *v1.Target_Slack:
		return channel.Target{Kind: channel.Slack, Secret: k.Slack.GetWebhookUrl()}
	case *v1.Target_Webhook:
		return channel.Target{Kind: channel.Webhook, Address: k.Webhook.GetUrl(), Secret: k.Webhook.GetSigningKey()}
	default:
		return channel.Target{}
	}
}

// toProto оставляет секреты пустыми.
func toProto(c channel.Channel) *v1.Channel {
	out := &v1.Channel{Id: c.ID, ProjectId: c.ProjectID, Name: c.Name, FailureThreshold: c.Threshold, Enabled: c.Enabled, Target: &v1.Target{}}
	switch c.Target.Kind {
	case channel.Telegram:
		out.Target.Kind = &v1.Target_Telegram{Telegram: &v1.Telegram{ChatId: c.Target.Address}}
	case channel.Slack:
		out.Target.Kind = &v1.Target_Slack{Slack: &v1.Slack{}}
	case channel.Webhook:
		out.Target.Kind = &v1.Target_Webhook{Webhook: &v1.Webhook{Url: c.Target.Address}}
	}
	return out
}
