package controller

import (
	"context"
	"strconv"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/gateway"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (e *Engine) connect(ctx context.Context, s api.NATGatewaySpec, refs *authVersions) (*gateway.Client, error) {
	var sec core.Secret
	if err := e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: string(s.CredentialsRef)}, &sec); err != nil {
		return nil, gateway.ErrConfig
	}
	refs.secret = string(sec.UID) + "/" + sec.ResourceVersion
	annotation := func(n string) string { return sec.Annotations[api.GroupVersion.Group+"/"+n] }
	port, err := strconv.ParseUint(annotation("port"), 10, 16)
	if err != nil || port == 0 {
		return nil, gateway.ErrConfig
	}
	auth := gateway.Credentials{Binding: gateway.Binding{Provider: annotation("provider"), Host: annotation("host"), Port: uint16(port), TLSServerName: annotation("tls-server-name"), CARef: annotation("ca-ref")}, Type: string(sec.Type), Username: string(sec.Data["username"]), Password: string(sec.Data["password"])}
	cfg := gateway.Config{Binding: gateway.Binding{Provider: s.Provider, Host: string(s.Host), TLSServerName: string(s.TLSServerName), CARef: string(s.CARef)}, SourceIP: string(s.SourceIP)}
	if sec.DeletionTimestamp != nil {
		return nil, gateway.ErrConfig
	}
	if s.Port != nil {
		cfg.Port = uint16(*s.Port)
	}
	if s.Timeouts != nil {
		cfg.ReadTimeout, _ = time.ParseDuration(string(s.Timeouts.Read))
		cfg.WriteTimeout, _ = time.ParseDuration(string(s.Timeouts.Write))
	}
	if s.CARef != "" {
		var ca core.ConfigMap
		if e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: string(s.CARef)}, &ca) != nil || ca.DeletionTimestamp != nil {
			return nil, gateway.ErrConfig
		}
		refs.ca = string(ca.UID) + "/" + ca.ResourceVersion
		cfg.CAPEM = []byte(ca.Data["ca.crt"])
	}
	if e.metrics != nil {
		cfg.Metrics = e.metrics.requests
	}
	return gateway.New(cfg, auth)
}

type authVersions struct{ secret, ca string }

func (v authVersions) current(ctx context.Context, e *Engine, g *api.NATGateway) bool {
	if v.secret == "" {
		return true
	}
	check := func(kind string, name api.Name, version string) bool {
		obj := new(meta.PartialObjectMetadata)
		obj.SetGroupVersionKind(core.SchemeGroupVersion.WithKind(kind))
		return e.Reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: string(name)}, obj) == nil && obj.DeletionTimestamp == nil && version == string(obj.UID)+"/"+obj.ResourceVersion
	}
	return check("Secret", g.Spec.CredentialsRef, v.secret) && (v.ca == "" || check("ConfigMap", g.Spec.CARef, v.ca))
}
