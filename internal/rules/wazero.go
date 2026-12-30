//go:build !js

package rules

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

var (
	// ErrTrap: модуль зупинився, не давши відповіді.
	ErrTrap = errors.New("rules: module trapped")
	// ErrVerdict: модуль відхилив операцію.
	ErrVerdict = errors.New("rules: rejected with code")
)

// maxCompiled це скільки скомпільованих модулів тримаємо готовими.
const maxCompiled = 64

// Engine виконує модулі у wazero. Методи не можна викликати одночасно.
type Engine struct {
	runtime  wazero.Runtime
	compiled map[core.ID]wazero.CompiledModule
	recent   []core.ID // спершу давні
}

var _ core.RulesEngine = (*Engine)(nil)

const features = api.CoreFeaturesV1 | api.CoreFeatureSignExtensionOps | api.CoreFeatureBulkMemoryOperations

// New створює рушій. Навмисно беремо інтерпретатор, а не компілятор wazero: модуль у
// 200 КіБ можна скласти так, що він компілюватиметься кілька секунд, і весь цей час хост
// стояв би. Звичайним правилам інтерпретатор не повільніший (D-31).
func New() *Engine { return newEngine(wazero.NewRuntimeConfigInterpreter()) }

func newEngine(cfg wazero.RuntimeConfig) *Engine {
	cfg = cfg.WithCoreFeatures(features).WithMemoryLimitPages(MaxPages).WithDebugInfoEnabled(false)
	return &Engine{runtime: wazero.NewRuntimeWithConfig(context.Background(), cfg), compiled: map[core.ID]wazero.CompiledModule{}}
}

// Close звільняє пам'ять скомпільованих модулів.
func (e *Engine) Close() error { return e.runtime.Close(context.Background()) }

func (e *Engine) compile(id core.ID, module []byte) (wazero.CompiledModule, error) {
	if c := e.compiled[id]; c != nil {
		return c, nil
	}
	metered, err := Meter(module)
	if err != nil {
		return nil, err
	}
	c, err := e.runtime.CompileModule(context.Background(), metered)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrModule, err)
	}
	if len(e.recent) == maxCompiled {
		e.compiled[e.recent[0]].Close(context.Background())
		delete(e.compiled, e.recent[0])
		e.recent = e.recent[1:]
	}
	e.compiled[id], e.recent = c, append(e.recent, id)
	return c, nil
}

// Check реалізує core.RulesEngine.
func (e *Engine) Check(module []byte) error {
	_, err := e.compile(core.RulesID(module), module)
	return err
}

// trap лишає від помилки wazero перший рядок: далі йде стек викликів.
func trap(err error) error {
	reason, _, _ := strings.Cut(err.Error(), "\n")
	return fmt.Errorf("%w: %s", ErrTrap, reason)
}

// Validate реалізує core.RulesEngine.
func (e *Engine) Validate(id core.ID, module, input []byte) error {
	c, err := e.compile(id, module)
	if err != nil {
		return err
	}
	if len(input) > MaxInput {
		return fmt.Errorf("%w: input of %d bytes", ErrTrap, len(input))
	}
	ctx := context.Background()
	// Без назви екземпляри не заважають один одному, а _start не викликаємо.
	inst, err := e.runtime.InstantiateModule(ctx, c, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	if err != nil {
		return trap(err)
	}
	defer inst.Close(ctx)
	call := func(name string, args ...uint64) (uint32, error) {
		out, err := inst.ExportedFunction(name).Call(ctx, args...)
		if err != nil {
			if inst.ExportedGlobal(ExportOOM).Get() != 0 {
				panic("rules: this machine has no memory left to run a module") // RULE-4b
			}
			return 0, trap(err)
		}
		return uint32(out[0]), nil
	}
	at, err := call(ExportAlloc, uint64(len(input)))
	if err != nil {
		return err
	}
	if !inst.Memory().Write(at, input) {
		return fmt.Errorf("%w: input does not fit at address %d", ErrTrap, at)
	}
	code, err := call(ExportValidate, uint64(at), uint64(len(input)))
	if err == nil && code != 0 {
		err = fmt.Errorf("%w %d", ErrVerdict, code)
	}
	return err
}
