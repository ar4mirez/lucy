package server

import (
	"context"
	"errors"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/audit"
	"github.com/ar4mirez/lucy/internal/backup"
)

func backupInfo(b backup.Info) api.BackupInfo {
	return api.BackupInfo{File: b.Name, At: b.At.UTC(), Seq: b.Seq, Bytes: b.Bytes}
}

func (s *Server) backups() (Backups, error) {
	if s.opts.Backups == nil {
		return nil, api.NewError(api.CodeUnavailable, "this daemon keeps no backups")
	}
	return s.opts.Backups, nil
}

func (s *Server) backupTake(ctx context.Context, _ *api.NoParams) (api.BackupInfo, error) {
	b, err := s.backups()
	if err != nil {
		return api.BackupInfo{}, err
	}
	caller, _ := api.CallerFrom(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), api.BackupTimeout)
	defer cancel()
	info, err := b.Take(ctx, caller.Actor())
	if err != nil {
		return api.BackupInfo{}, err
	}
	return backupInfo(info), nil
}

func (s *Server) backupList(context.Context, *api.NoParams) (api.BackupList, error) {
	b, err := s.backups()
	if err != nil {
		return api.BackupList{}, err
	}
	all, err := b.List()
	if err != nil {
		return api.BackupList{}, err
	}
	out := api.BackupList{Dir: b.Dir(), Backups: []api.BackupInfo{}}
	for _, i := range all {
		out.Backups = append(out.Backups, backupInfo(i))
	}
	return out, nil
}

func (s *Server) backupCopy(ctx context.Context, p *api.BackupCopyParams) (api.BackupCopyResult, error) {
	b, err := s.backups()
	if err != nil {
		return api.BackupCopyResult{}, err
	}
	caller, _ := api.CallerFrom(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), api.BackupTimeout)
	defer cancel()
	info, dst, err := b.Copy(ctx, p.To, caller.Actor())
	if errors.Is(err, backup.ErrDestination) {
		reason := strings.TrimPrefix(err.Error(), backup.ErrDestination.Error()+": ")
		return api.BackupCopyResult{}, api.FieldError(api.CodeInvalidParams, "to", reason+"; name an existing directory, as an absolute path, that only you can write and that is outside lucy's own directories")
	}
	if err != nil {
		return api.BackupCopyResult{}, err
	}
	return api.BackupCopyResult{File: info.Name, Path: dst}, nil
}

func (s *Server) auditExport(ctx context.Context, p *api.AuditExportParams) (api.AuditExportResult, error) {
	if s.opts.Audit == nil {
		return api.AuditExportResult{}, api.NewError(api.CodeUnavailable, "this daemon exports no audit chain")
	}
	caller, _ := api.CallerFrom(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), api.BackupTimeout)
	defer cancel()
	x, err := s.opts.Audit.Export(ctx, p.Org, p.To, caller.Actor())
	if errors.Is(err, audit.ErrExportOrg) {
		return api.AuditExportResult{}, api.FieldError(api.CodeInvalidParams, "org", "name an org as `lucy proof key ls` shows it")
	}
	if errors.Is(err, backup.ErrDestination) {
		reason := strings.TrimPrefix(err.Error(), backup.ErrDestination.Error()+": ")
		return api.AuditExportResult{}, api.FieldError(api.CodeInvalidParams, "to", reason+"; name an existing directory, as an absolute path, that only you can write and that is outside lucy's own directories")
	}
	if err != nil {
		return api.AuditExportResult{}, err
	}
	return api.AuditExportResult{File: x.File, Bundle: x.Bundle, SHA256: x.SHA256, Entries: x.Entries, Head: x.Head, ThroughSeq: x.ThroughSeq, KeyID: x.KeyID}, nil
}
