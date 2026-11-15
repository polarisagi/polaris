// Tool-layer adapters used by bootTools.
package main

import (
	"context"
	"os"

	"github.com/polarisagi/polaris/internal/action"
	"github.com/polarisagi/polaris/internal/extension/skill"
	"github.com/polarisagi/polaris/internal/sandbox"
	"github.com/polarisagi/polaris/internal/security/token"
	"github.com/polarisagi/polaris/pkg/apperr"
	"github.com/polarisagi/polaris/pkg/types"
)

// deduplicatePaths 对路径列表去重（保持原顺序，忽略空串）。
// 防止 bwrap --bind-try 对同一目录重复绑定（无害但产生警告日志）。
func deduplicatePaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, dup := seen[p]; !dup {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	return out
}

type inlineTokenVerifier struct{}

func (v *inlineTokenVerifier) Verify(t *token.Token) error {
	if err := action.GetTokenManager().Verify(t); err != nil {
		return apperr.Wrap(apperr.CodeForbidden, "inlineTokenVerifier: token 校验失败", err)
	}
	return nil
}

var _ sandbox.TokenVerifier = (*inlineTokenVerifier)(nil)

type scriptExecutorAdapter struct {
	sbx *sandbox.ContainerSandbox
}

func (a *scriptExecutorAdapter) ExecuteTest(ctx context.Context, scriptBytes []byte, input []byte) ([]byte, error) {
	if a.sbx == nil {
		return nil, apperr.New(apperr.CodeInternal, "container sandbox not available")
	}
	tmpFile, err := os.CreateTemp("", "skill_test_*.js")
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "failed to create temp file for test skill", err)
	}
	defer os.Remove(tmpFile.Name())
	if _, err := tmpFile.Write(scriptBytes); err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "failed to write test skill script", err)
	}
	tmpFile.Close()
	res, err := a.sbx.RunScript(ctx, "test_skill", tmpFile.Name(), input, types.TrustCommunity)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "failed to run test skill script", err)
	}
	return res, nil
}

type pipelineValidatorAdapter struct {
	pipeline *skill.SkillValidationPipeline
}

func (a *pipelineValidatorAdapter) Analyze(code []byte) (bool, []string, error) {
	res, err := a.pipeline.Validate(code, 0)
	if err != nil {
		return false, nil, apperr.Wrap(apperr.CodeInternal, "pipeline validation failed", err)
	}
	return res.Passed, nil, nil
}

func (a *pipelineValidatorAdapter) Assess(code []byte) (int, int) {
	res, err := a.pipeline.Validate(code, 0)
	if err != nil {
		return 1, 3 // default to medium/3 on error
	}
	return res.RiskLevel, res.SandboxTier
}
