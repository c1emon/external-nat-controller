package controller

import (
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"strings"

	api "external-nat.clemon.icu/controller/api/v1alpha1"

	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func connection(s api.NATGatewaySpec) string {
	source := string(s.SourceIP)
	if ip, e := netip.ParseAddr(source); e == nil {
		source = ip.String()
	}
	data, _ := json.Marshal([]string{s.Provider, s.Endpoint(), source, strings.ToLower(strings.TrimSuffix(string(s.TLSServerName), ".")), string(s.CredentialsRef), string(s.CARef)})
	return string(data)
}

func fresh() string { return string(uuid.NewUUID()) }
func identity(g *api.NATGateway) {
	s := &g.Status
	if s.GatewayUID != string(g.UID) || s.Connection != connection(g.Spec) {
		s.GatewayUID = string(g.UID)
		s.Connection = connection(g.Spec)
		s.Interfaces = nil
		s.FreezeControls = nil
		s.ConfirmedBy = ""
		s.ConfirmationID = fresh()
	}
	ids := map[api.GroupName]string{}
	for _, v := range s.ExternalIPGroups {
		ids[v.Name] = v.GroupID
	}
	s.ExternalIPGroups = nil
	for _, v := range g.Spec.ExternalIPGroups {
		id := ids[v.Name]
		if id == "" {
			id = fresh()
		}
		s.ExternalIPGroups = append(s.ExternalIPGroups, api.GroupIdentity{Name: v.Name, GroupID: id})
	}
	freezeControls(g)
	s.ObservedGeneration = g.Generation
}

func (e *Engine) save(ctx context.Context, g *api.NATGateway, prev api.NATGatewayStatus) error {
	if reflect.DeepEqual(prev, g.Status) {
		return nil
	}
	if err := e.Client.Status().Update(ctx, g); err != nil {
		return err
	}
	var live api.NATGateway
	if err := e.Reader.Get(ctx, client.ObjectKeyFromObject(g), &live); err != nil {
		return err
	}
	if live.UID != g.UID || live.ResourceVersion != g.ResourceVersion {
		return errSync
	}
	*g = live
	e.gatewayEvents(g, prev)
	return nil
}
