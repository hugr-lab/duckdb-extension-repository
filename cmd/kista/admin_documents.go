package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// sourceArg refuses, as a usage error, an argument that is no source's form (spec 0053 phase 5c-4):
// a source is tenant:<name>, upstream:<name> or a removed upstream's upstream-id:<id>.
func sourceArg(s string) error {
	if !store.SourceForm(s) {
		return fmt.Errorf("%w: %q is no source: a source is tenant:<name>, upstream:<name> or upstream-id:<id>", errUsage, s)
	}
	return nil
}

// documents manages a tenant's visibility rows (spec 0053 phase 5b-2; its CLI phase 5c-4): the entries,
// of any source, whose documents the tenant sees beyond its own source's, as GET, PUT and DELETE
// /api/v1/tenants/{t}/documents… do; documents.set and documents.clear are told in the tenant, at the
// server and in the source's tenant.
func (a *adminCmd) documents(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("documents", flag.ContinueOnError)
	ptype := fs.String("type", "", "") // spec 0034: the entry's package type
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	att := a.svc.Attachments
	switch {
	case sub == "list" && len(pos) == 1 && *ptype == "": // every type's rows
		// the first page before the table: an unknown tenant fails the command (exit 1); a later
		// page's failure is printed where it stopped
		const page = 500
		rows, err := att.TenantDocuments(ctx, a.actor, pos[0], store.TenantDocumentsAfter{}, page)
		if err != nil {
			return err
		}
		a.table("SOURCE\tNAME\tTYPE\tSET BY\tSET AT", func(w io.Writer) {
			for {
				for _, r := range rows {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Label, r.Name, r.PackageType, r.SetBy, ts(r.SetAt))
				}
				if len(rows) < page {
					return
				}
				// the keyset is the stored row's (type, source, name)
				l := rows[len(rows)-1]
				after := store.TenantDocumentsAfter{PackageType: l.PackageType, Source: l.Source, Name: l.Name}
				if rows, err = att.TenantDocuments(ctx, a.actor, pos[0], after, page); err != nil {
					fmt.Fprintf(w, "error: %v\n", err)
					return
				}
			}
		})
	case (sub == "set" || sub == "clear") && len(pos) == 3:
		if err := sourceArg(pos[1]); err != nil {
			return err
		}
		typ, err := pkgtype.Parse(*ptype)
		if err != nil {
			return err
		}
		pkg := pkgtype.Key{Type: typ, Name: pos[2]}
		if sub == "clear" {
			if err := att.ClearTenantDocuments(ctx, a.actor, pos[0], pos[1], pkg); err != nil {
				return err
			}
			a.logf("documents clear %s %s %s", pos[0], pos[1], pos[2])
			return nil
		}
		_, created, err := att.SetTenantDocuments(ctx, a.actor, pos[0], pos[1], pkg)
		if err != nil {
			return err
		}
		if !created {
			fmt.Fprintln(a.errw, "the tenant sees the entry's documents already")
			return nil
		}
		a.logf("documents set %s %s %s", pos[0], pos[1], pos[2])
	default:
		return errUsage
	}
	return nil
}
