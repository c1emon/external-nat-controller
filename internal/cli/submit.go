package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"time"

	api "external-nat.clemon.icu/controller/api/v1alpha1"
	"external-nat.clemon.icu/controller/internal/admission"
	auth "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func authorize(ctx context.Context, c client.Client, verb, name string) error {
	review := &auth.SelfSubjectAccessReview{Spec: auth.SelfSubjectAccessReviewSpec{ResourceAttributes: &auth.ResourceAttributes{
		Group: api.GroupVersion.Group, Version: api.GroupVersion.Version, Resource: "natgatewayactions", Verb: verb, Name: name,
	}}}
	if err := c.Create(ctx, review); err != nil {
		return err
	}
	if !review.Status.Allowed || review.Status.Denied || review.Status.EvaluationError != "" {
		if verb == "get" {
			return problem("无法确认操作结果读取权限，未提交。请检查 get natgatewayactions 权限")
		}
		return problem("无法确认操作创建权限，未提交。请检查 create natgatewayactions 权限")
	}
	return nil
}

// A terminal read may block across SIGINT. The process exits on cancellation,
// so don't require another keystroke before returning to the caller.
func confirm(ctx context.Context, in io.Reader) bool {
	answer := make(chan bool, 1)
	go func() {
		line, err := bufio.NewReader(io.LimitReader(in, 64)).ReadString('\n')
		answer <- err == nil && strings.TrimSpace(line) == "yes"
	}()
	select {
	case ok := <-answer:
		return ok && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func submit(ctx context.Context, c client.Client, o options, in io.Reader, out, stderr io.Writer) error {
	// Assign a unique name before the POST so even a lost reply is traceable.
	name := o.verb + "-" + string(uuid.NewUUID())
	if err := authorize(ctx, c, "create", ""); err != nil {
		return err
	}
	if o.wait {
		if err := authorize(ctx, c, "get", name); err != nil {
			return err
		}
	}
	prepare := gatewayAction
	if o.resource == "mapping" {
		prepare = cleanupAction
	}
	spec, summary, err := prepare(ctx, c, o)
	if err != nil {
		return err
	}
	if !o.yes {
		if summary == "" {
			return problem("缺少确认信息，未提交")
		}
		if _, err := fmt.Fprintf(stderr, "%s\n输入 yes 确认操作，其他输入取消：", summary); err != nil {
			return problem("无法显示确认信息，未提交")
		}
		if !confirm(ctx, in) {
			return problem("已取消，未提交")
		}
		checked, current, err := prepare(ctx, c, o)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(checked, spec) || current != summary {
			return problem("目标或确认条件已变化，未提交，请重新核实")
		}
	}
	a := &api.NATGatewayAction{ObjectMeta: meta.ObjectMeta{Name: name}, Spec: spec}
	raw, err := json.Marshal(a)
	if err != nil || !admission.ActionFits(len(raw), len(spec.Entries)) {
		return problem("操作结果可能超出容量，请拆批确认")
	}
	if ctx.Err() != nil {
		return problem("已取消，未提交")
	}
	if err := c.Create(ctx, a); err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) {
			return err
		}
		return uncertain(name)
	}
	fmt.Fprintf(stderr, "已提交 %s\n", name)
	if a.Name != name || a.UID == "" || !reflect.DeepEqual(a.Spec, spec) {
		return uncertain(name)
	}
	if !o.wait {
		if o.output == "table" {
			_, err := fmt.Fprintln(out, name)
			return err
		}
		return renderViews(out, o.output, "", []view{{"name": name}}, true)
	}
	return waitResult(ctx, c, o, a, out)
}

func uncertain(name string) error {
	return problem("结果尚未确认，操作可能继续执行，请先查询 kubectl ext-nat action describe " + name + "，不要重复提交")
}

func waitResult(ctx context.Context, c client.Client, o options, submitted *api.NATGatewayAction, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		var a api.NATGatewayAction
		err := c.Get(ctx, client.ObjectKeyFromObject(submitted), &a)
		if err != nil {
			if apierrors.IsForbidden(err) {
				return problem("无权读取已提交的操作 " + submitted.Name + "，请授权后查询原操作")
			}
			return uncertain(submitted.Name)
		}
		if a.UID != submitted.UID || !reflect.DeepEqual(a.Spec, submitted.Spec) {
			return uncertain(submitted.Name)
		}
		s := a.Status
		if s.Phase == "Completed" && s.FinishedAt != nil {
			if err := printAction(out, o.output, &a); err != nil {
				return err
			}
			switch s.Result {
			case "Succeeded":
				return nil
			case "PartialSuccess", "Failed":
				return problem("操作未全部成功，请核对操作结果和逐项原因")
			default:
				return uncertain(a.Name)
			}
		}
		select {
		case <-ctx.Done():
			return uncertain(submitted.Name)
		case <-ticker.C:
		}
	}
}
