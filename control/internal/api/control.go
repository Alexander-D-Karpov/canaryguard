package api

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "go.akarpov.ru/canaryguard/api/gen/go/canaryguard/v1"
	"go.akarpov.ru/canaryguard/common/auth"
	"go.akarpov.ru/canaryguard/common/errs"
	"go.akarpov.ru/canaryguard/common/id"
	"go.akarpov.ru/canaryguard/control/internal/project"
	"go.akarpov.ru/canaryguard/control/internal/scenario"
	"go.akarpov.ru/canaryguard/control/internal/secret"
)

func projectID(ctx context.Context, raw string) (string, error) {
	p, err := id.Parse("project", raw)
	if err != nil {
		return "", err
	}
	return p, auth.From(ctx).CheckProject(p)
}

type Projects struct{ Store *project.Store }

func (s *Projects) CreateProject(ctx context.Context, req *v1.CreateProjectRequest) (*v1.CreateProjectResponse, error) {
	if len(auth.From(ctx).Projects) > 0 {
		return nil, fmt.Errorf("this key is limited to its projects and cannot create new ones: %w", errs.Denied)
	}
	p, err := s.Store.Create(ctx, req.GetName(), req.GetDescription())
	if err != nil {
		return nil, err
	}
	return &v1.CreateProjectResponse{Project: projectToProto(p)}, nil
}

func (s *Projects) GetProject(ctx context.Context, req *v1.GetProjectRequest) (*v1.GetProjectResponse, error) {
	pid, err := projectID(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	p, err := s.Store.Get(ctx, pid)
	if err != nil {
		return nil, err
	}
	return &v1.GetProjectResponse{Project: projectToProto(p)}, nil
}

func (s *Projects) ListProjects(ctx context.Context, _ *v1.ListProjectsRequest) (*v1.ListProjectsResponse, error) {
	projects, err := s.Store.List(ctx, auth.From(ctx).Projects)
	if err != nil {
		return nil, err
	}
	out := &v1.ListProjectsResponse{Projects: make([]*v1.Project, len(projects))}
	for i, p := range projects {
		out.Projects[i] = projectToProto(p)
	}
	return out, nil
}

func (s *Projects) UpdateProject(ctx context.Context, req *v1.UpdateProjectRequest) (*v1.UpdateProjectResponse, error) {
	pid, err := projectID(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	p, err := s.Store.Update(ctx, pid, req.GetName(), req.GetDescription())
	if err != nil {
		return nil, err
	}
	return &v1.UpdateProjectResponse{Project: projectToProto(p)}, nil
}

// DeleteProject удаляет проект со сценариями и секретами.
func (s *Projects) DeleteProject(ctx context.Context, req *v1.DeleteProjectRequest) (*v1.DeleteProjectResponse, error) {
	pid, err := projectID(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	if err := s.Store.Delete(ctx, pid); err != nil {
		return nil, err
	}
	return &v1.DeleteProjectResponse{}, nil
}

func projectToProto(p project.Project) *v1.Project {
	return &v1.Project{Id: p.ID, Name: p.Name, Description: p.Description, CreatedAt: timestamppb.New(p.CreatedAt)}
}

type Scenarios struct{ Store *scenario.Store }

func (s *Scenarios) load(ctx context.Context, raw string) (scenario.Scenario, error) {
	sid, err := id.Parse("scenario", raw)
	if err != nil {
		return scenario.Scenario{}, err
	}
	sc, err := s.Store.Get(ctx, sid)
	if err != nil {
		return scenario.Scenario{}, err
	}
	if auth.From(ctx).CheckProject(sc.ProjectID) != nil {
		return scenario.Scenario{}, fmt.Errorf("scenario %s: %w", sid, errs.NotFound)
	}
	return sc, nil
}

func (s *Scenarios) CreateScenario(ctx context.Context, req *v1.CreateScenarioRequest) (*v1.CreateScenarioResponse, error) {
	pid, err := projectID(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	sc, err := s.Store.Create(ctx, pid, req.GetName(), specFromProto(req.GetSpec()))
	if err != nil {
		return nil, err
	}
	return &v1.CreateScenarioResponse{Scenario: scenarioToProto(sc)}, nil
}

// GetScenario возвращает сценарий со ссылками на секреты, без их значений.
func (s *Scenarios) GetScenario(ctx context.Context, req *v1.GetScenarioRequest) (*v1.GetScenarioResponse, error) {
	sc, err := s.load(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	return &v1.GetScenarioResponse{Scenario: scenarioToProto(sc)}, nil
}

func (s *Scenarios) ListScenarios(ctx context.Context, req *v1.ListScenariosRequest) (*v1.ListScenariosResponse, error) {
	pid, err := projectID(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	scenarios, err := s.Store.List(ctx, pid)
	if err != nil {
		return nil, err
	}
	out := &v1.ListScenariosResponse{Scenarios: make([]*v1.Scenario, len(scenarios))}
	for i, sc := range scenarios {
		out.Scenarios[i] = scenarioToProto(sc)
	}
	return out, nil
}

// UpdateScenario заменяет описание целиком. Уже выданные запуски не меняются.
func (s *Scenarios) UpdateScenario(ctx context.Context, req *v1.UpdateScenarioRequest) (*v1.UpdateScenarioResponse, error) {
	sc, err := s.load(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	if sc, err = s.Store.Update(ctx, sc.ID, req.GetName(), specFromProto(req.GetSpec())); err != nil {
		return nil, err
	}
	return &v1.UpdateScenarioResponse{Scenario: scenarioToProto(sc)}, nil
}

func (s *Scenarios) DeleteScenario(ctx context.Context, req *v1.DeleteScenarioRequest) (*v1.DeleteScenarioResponse, error) {
	sc, err := s.load(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	if err := s.Store.Delete(ctx, sc.ID); err != nil {
		return nil, err
	}
	return &v1.DeleteScenarioResponse{}, nil
}

// ResolveScenario отдаёт сценарий с секретами. Зовёт его только scheduler.
func (s *Scenarios) ResolveScenario(ctx context.Context, req *v1.ResolveScenarioRequest) (*v1.ResolveScenarioResponse, error) {
	sid, err := id.Parse("scenario", req.GetId())
	if err != nil {
		return nil, err
	}
	sc, err := s.Store.Resolve(ctx, sid)
	if err != nil {
		return nil, err
	}
	return &v1.ResolveScenarioResponse{Scenario: scenarioToProto(sc)}, nil
}

func specFromProto(s *v1.ScenarioSpec) scenario.Spec {
	return scenario.Spec{
		Image: s.GetImage(), Command: s.GetCommand(), Env: s.GetEnv(),
		Limits: scenario.Limits{
			CPUMillis: s.GetLimits().GetCpuMillis(), MemoryMB: s.GetLimits().GetMemoryMb(), PIDs: s.GetLimits().GetPids(),
		},
		Timeout: s.GetTimeout().AsDuration(), SilenceTimeout: s.GetSilenceTimeout().AsDuration(),
	}
}

func scenarioToProto(sc scenario.Scenario) *v1.Scenario {
	return &v1.Scenario{
		Id: sc.ID, ProjectId: sc.ProjectID, Name: sc.Name, CreatedAt: timestamppb.New(sc.CreatedAt),
		Spec: &v1.ScenarioSpec{
			Image: sc.Spec.Image, Command: sc.Spec.Command, Env: sc.Spec.Env,
			Limits: &v1.Limits{
				CpuMillis: sc.Spec.Limits.CPUMillis, MemoryMb: sc.Spec.Limits.MemoryMB, Pids: sc.Spec.Limits.PIDs,
			},
			Timeout: durationpb.New(sc.Spec.Timeout), SilenceTimeout: durationpb.New(sc.Spec.SilenceTimeout),
		},
	}
}

type Secrets struct{ Store *secret.Store }

func (s *Secrets) PutSecret(ctx context.Context, req *v1.PutSecretRequest) (*v1.PutSecretResponse, error) {
	pid, err := projectID(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	sec, err := s.Store.Put(ctx, pid, req.GetName(), req.GetValue())
	if err != nil {
		return nil, err
	}
	return &v1.PutSecretResponse{Secret: secretToProto(sec)}, nil
}

// ListSecrets возвращает имена, значений в ответе нет.
func (s *Secrets) ListSecrets(ctx context.Context, req *v1.ListSecretsRequest) (*v1.ListSecretsResponse, error) {
	pid, err := projectID(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	secrets, err := s.Store.List(ctx, pid)
	if err != nil {
		return nil, err
	}
	out := &v1.ListSecretsResponse{Secrets: make([]*v1.Secret, len(secrets))}
	for i, sec := range secrets {
		out.Secrets[i] = secretToProto(sec)
	}
	return out, nil
}

func (s *Secrets) DeleteSecret(ctx context.Context, req *v1.DeleteSecretRequest) (*v1.DeleteSecretResponse, error) {
	pid, err := projectID(ctx, req.GetProjectId())
	if err != nil {
		return nil, err
	}
	if err := s.Store.Delete(ctx, pid, req.GetName()); err != nil {
		return nil, err
	}
	return &v1.DeleteSecretResponse{}, nil
}

func secretToProto(s secret.Secret) *v1.Secret {
	return &v1.Secret{Name: s.Name, UpdatedAt: timestamppb.New(s.UpdatedAt)}
}
