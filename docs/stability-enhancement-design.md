# Agent runtime reliability design

## Executive summary

Structured output errors can stop valid requests before any tool runs. This design preserves structured planning and adds successive recovery options, from deterministic repair to fallback execution.

## Core problems

### 1. A single point of failure
```
Request → Planner → Validation → [Failure] → Repair → [Failure] → Run failure
                                  ↑
                       Dependence on precise LLM output
```

### 2. Typical failures
- **Tools without schemas** can lead the planner to generate invalid bindings when MCP tools omit `output_schema`.
- **Complex branches** make valid JSON harder to generate.
- **Budget conflicts** prevent the plan from satisfying tool constraints.
- **Semantic conflicts** arise when a replacement lacks compatible capabilities.

### 3. Root causes
1. Strict validation without recovery rejects legitimate requests.
2. Repair depends entirely on LLM retries and lacks deterministic fixes.
3. The runtime cannot simplify a plan or execute a subset.
4. One step failure can stop the entire run.

## Layered recovery

```
Layer 1  Constraint-aware planner reduces errors
   ↓ [Failure]
Layer 2  Rule-based repair corrects known problems
   ↓ [Failure]
Layer 3  LLM repair handles unfamiliar patterns
   ↓ [Failure]
Layer 4  Plan simplification reduces execution complexity
   ↓ [Failure]
Layer 5  Emergency execution preserves basic functionality
```

### Layer 1. Constraint-aware planning

**Prompt construction**

```go
// plan/prompt_builder.go
type PromptContext struct {
    Tools        []model.ToolSpec
    UserGoal     string
    Constraints  []string
    Examples     []PlanExample
    PreviousErrors []ValidationError // Learn from earlier failures
}

func BuildPlannerPrompt(ctx PromptContext) string {
    // Build the prompt with current constraints.
    rules := []string{
        "Return only executable JSON in the form {version,steps}",
    }
    
    // Add rules based on tool characteristics.
    if hasSchemalessTools(ctx.Tools) {
        rules = append(rules, 
            "Tools with null output_schema cannot serve as binding sources",
            "Combine chains that require observations using mode='agentic'",
        )
    }
    
    // Include negative examples from prior errors.
    if len(ctx.PreviousErrors) > 0 {
        rules = append(rules, fmt.Sprintf(
            "Avoid this error: %s",
            summarizeErrors(ctx.PreviousErrors),
        ))
    }
    
    return buildFullPrompt(ctx.UserGoal, ctx.Tools, rules, ctx.Examples)
}
```

**Tool classification and mode selection**

```go
// plan/tool_analyzer.go
type ToolPattern string

const (
    PatternDeterministic  ToolPattern = "deterministic"   // Schema supports bindings
    PatternSchemaless     ToolPattern = "schemaless"      // No schema
    PatternChain          ToolPattern = "chain"           // Observations feed later calls
    PatternParallel       ToolPattern = "parallel"        // Independent calls
)

type ToolChainAnalysis struct {
    Patterns      []ToolPattern
    Recommendation string  // "use_agentic" | "use_bindings" | "mixed"
    MaxComplexity int      // Estimated difficulty
}

func AnalyzeToolChain(tools []model.ToolSpec, goal string) ToolChainAnalysis {
    // Analyze tool capabilities statically.
    patterns := []ToolPattern{}
    
    hasSchemaless := false
    for _, tool := range tools {
        if tool.OutputSchema == nil {
            hasSchemaless = true
            patterns = append(patterns, PatternSchemaless)
        }
    }
    
    // Recommend a strategy based on the pattern.
    if hasSchemaless && needsChaining(tools, goal) {
        return ToolChainAnalysis{
            Patterns: patterns,
            Recommendation: "use_agentic",
            MaxComplexity: 2, // Limit complexity
        }
    }
    
    return ToolChainAnalysis{
        Patterns: patterns,
        Recommendation: "use_bindings",
        MaxComplexity: 5,
    }
}
```

### Layer 2. Rule-based repair

**Correct known failure patterns automatically**

```go
// plan/rule_fixer.go
type RuleFixer struct {
    Rules []FixRule
}

type FixRule interface {
    Match(p plan.Plan, err error) bool
    Apply(p plan.Plan, tools []model.ToolSpec) (plan.Plan, bool, error)
}

// Rule 1 converts bindings without schemas to agentic steps.
type SchemalessBindingFix struct{}

func (f *SchemalessBindingFix) Match(p plan.Plan, err error) bool {
    return strings.Contains(err.Error(), "absent from") && 
           strings.Contains(err.Error(), "output schema")
}

func (f *SchemalessBindingFix) Apply(p plan.Plan, tools []model.ToolSpec) (plan.Plan, bool, error) {
    // Find affected steps.
    problematicSteps := []plan.Step{}
    sourceSteps := map[string]plan.Step{}
    
    for _, step := range p.Steps {
        sourceSteps[step.ID] = step
    }
    
    for _, step := range p.Steps {
        for _, binding := range step.Bindings {
            source := sourceSteps[binding.SourceStep]
            tool, _ := findToolByCapability(tools, source.Capability)
            
            // Detect bindings without source schemas.
            if tool.OutputSchema == nil {
                problematicSteps = append(problematicSteps, source, step)
            }
        }
    }
    
    if len(problematicSteps) == 0 {
        return p, false, nil
    }
    
    // Merge into a single agentic step.
    capabilities := []string{}
    for _, step := range problematicSteps {
        capabilities = append(capabilities, step.Capability)
    }
    
    agenticStep := plan.Step{
        ID:               generateID("agentic-fix"),
        Mode:             plan.StepModeAgentic,
        Goal:             extractGoal(problematicSteps),
        SuccessCriteria:  "Use tool observations to complete the task. Ask for missing information.",
        Capabilities:     unique(capabilities),
        ToolBudget:       plan.ToolCallBudget{
            Min: 1,
            Max: min(len(capabilities)*2, 5),
            RequiredSuccesses: 1,
        },
    }
    
    // Replace the original steps.
    newPlan := removeSteps(p, problematicSteps)
    newPlan.Steps = append(newPlan.Steps, agenticStep)
    newPlan.Version++
    
    return newPlan.Normalize()
}

// Rule 2 resolves budget conflicts.
type BudgetConflictFix struct{}

func (f *BudgetConflictFix) Match(p plan.Plan, err error) bool {
    return strings.Contains(err.Error(), "tool_budget") ||
           strings.Contains(err.Error(), "budget")
}

func (f *BudgetConflictFix) Apply(p plan.Plan, tools []model.ToolSpec) (plan.Plan, bool, error) {
    fixed := false
    for i := range p.Steps {
        if p.Steps[i].Mode == plan.StepModeAgentic {
            budget := &p.Steps[i].ToolBudget
            
            // Correct invalid budget values.
            if budget.Min < 0 {
                budget.Min = 0
                fixed = true
            }
            if budget.Max < 1 {
                budget.Max = len(p.Steps[i].Capabilities) * 2
                fixed = true
            }
            if budget.Min > budget.Max {
                budget.Min = budget.Max / 2
                fixed = true
            }
            if budget.RequiredSuccesses > budget.Max {
                budget.RequiredSuccesses = budget.Max
                fixed = true
            }
        }
    }
    
    if fixed {
        p.Version++
        return p.Normalize()
    }
    return p, false, nil
}

// Rule 3 resolves dependency cycles.
type CircularDependencyFix struct{}

func (f *CircularDependencyFix) Match(p plan.Plan, err error) bool {
    return strings.Contains(err.Error(), "cycle") ||
           strings.Contains(err.Error(), "circular")
}

func (f *CircularDependencyFix) Apply(p plan.Plan, tools []model.ToolSpec) (plan.Plan, bool, error) {
    // Find cycles using a topological sort.
    sorted, hasCycle := topologicalSort(p.Steps)
    if !hasCycle {
        return p, false, nil
    }
    
    // Remove the weakest dependency to break the cycle.
    p.Steps = removeWeakestDependency(sorted)
    p.Version++
    return p.Normalize()
}
```

**Integrating rule-based repair**

```go
// plan/planner.go
func (p *ModelPlanner) PlanWithAutoFix(ctx context.Context, input string, tools []model.ToolSpec) (plan.Plan, error) {
    // First attempt
    result, err := p.Plan(ctx, input, tools)
    if err == nil {
        return result, nil
    }
    
    // Apply repair rules.
    fixer := &RuleFixer{
        Rules: []FixRule{
            &SchemalessBindingFix{},
            &BudgetConflictFix{},
            &CircularDependencyFix{},
        },
    }
    
    for _, rule := range fixer.Rules {
        if rule.Match(result, err) {
            fixed, applied, fixErr := rule.Apply(result, tools)
            if fixErr != nil {
                continue
            }
            if applied {
                // Validate the repaired plan.
                if validateErr := fixed.Validate(); validateErr == nil {
                    if validateErr := plan.ValidateAgainstTools(fixed, tools); validateErr == nil {
                        p.trace("rule_fixer.success", map[string]any{
                            "rule": fmt.Sprintf("%T", rule),
                            "original_error": err.Error(),
                        })
                        return fixed, nil
                    }
                }
            }
        }
    }
    
    // Continue with LLM repair when rules fail.
    return result, err
}
```

### Layer 3. Targeted LLM repair

**Include the failure context**

```go
// plan/enhanced_repair.go
func BuildRepairPrompt(original plan.Plan, validationErr error, tools []model.ToolSpec) string {
    // Classify the error.
    errorType := classifyError(validationErr)
    
    prompt := "Repair the plan based on this validation error.\n" + validationErr.Error() + "\n\n"
    
    // Provide guidance specific to the failure.
    switch errorType {
    case "schema_missing":
        prompt += `
Handling missing schemas
1. Find tools with null output_schema in the catalog.
2. Never create a binding source_path for those tools.
3. Use mode "agentic" to chain calls when necessary.
   {
     "id": "combined",
     "mode": "agentic",
     "goal": "A specific objective",
     "success_criteria": "Conditions for success",
     "capabilities": ["tool1", "tool2"],
     "tool_budget": {"min": 1, "max": 3, "required_successes": 1}
   }
`
    case "budget_invalid":
        prompt += `
Repairing budgets
1. Ensure 0 <= min <= max.
2. Ensure 0 <= required_successes <= max.
3. Set max >= 1.
4. Choose a reasonable cap for agentic steps, typically 2 to 5 calls.
`
    case "binding_invalid":
        prompt += `
Repairing bindings
1. Verify source_path exists in the source tool's output_schema.
2. Verify target_path exists in the target tool's input_schema.
3. If the source output_schema is null, remove the binding and use agentic mode.
`
    }
    
    // Append tool details.
    prompt += "\nAvailable tool details\n" + formatToolDetails(tools)
    
    return prompt
}
```

### Layer 4. Plan simplification

**Fallback strategies**

```go
// plan/simplifier.go
type Simplifier struct {
    MaxAgenticTools int
    AllowPartialExecution bool
}

func (s *Simplifier) SimplifyPlan(p plan.Plan, tools []model.ToolSpec) (plan.Plan, error) {
    // Strategy 1 removes optional steps.
    essentialSteps := filterEssentialSteps(p.Steps)
    
    // Strategy 2 combines all steps into one agentic step.
    if len(essentialSteps) > 1 && s.MaxAgenticTools > 0 {
        return s.mergeToAgentic(p, essentialSteps, tools)
    }
    
    // Strategy 3 runs only the first viable step.
    if s.AllowPartialExecution && len(essentialSteps) > 0 {
        return plan.Plan{
            ID:      p.ID,
            Goal:    p.Goal,
            Version: p.Version + 1,
            Steps:   []plan.Step{essentialSteps[0]},
        }, nil
    }
    
    return p, fmt.Errorf("cannot simplify plan further")
}

func (s *Simplifier) mergeToAgentic(p plan.Plan, steps []plan.Step, tools []model.ToolSpec) (plan.Plan, error) {
    capabilities := []string{}
    for _, step := range steps {
        if step.Mode == plan.StepModeAgentic {
            capabilities = append(capabilities, step.Capabilities...)
        } else {
            capabilities = append(capabilities, step.Capability)
        }
    }
    
    // Limit the number of tools.
    if len(capabilities) > s.MaxAgenticTools {
        capabilities = capabilities[:s.MaxAgenticTools]
    }
    
    unified := plan.Step{
        ID:   "simplified-agentic",
        Mode: plan.StepModeAgentic,
        Goal: p.Goal,
        SuccessCriteria: "Complete as much of the task as possible and explain any limitations.",
        Capabilities: unique(capabilities),
        ToolBudget: plan.ToolCallBudget{
            Min: 0,
            Max: min(len(capabilities)*2, s.MaxAgenticTools*2),
            RequiredSuccesses: 0, // Allow partial success
        },
    }
    
    return plan.Plan{
        ID:      p.ID,
        Goal:    p.Goal,
        Version: p.Version + 1,
        Steps:   []plan.Step{unified},
    }, nil
}
```

### Layer 5. Emergency execution

**Execute directly without a plan**

```go
// plan/emergency.go
type EmergencyExecutor struct {
    AllowedTools []string
    MaxAttempts  int
}

func (e *EmergencyExecutor) Execute(ctx context.Context, userGoal string, tools []model.ToolSpec, model model.Model) (*Response, error) {
    // Create a minimal ReAct loop.
    runner := react.Runner{
        Model:        model,
        Registry:     buildRegistry(tools, e.AllowedTools),
        DisableTools: len(e.AllowedTools) == 0,
        Budget: react.Budget{
            MaxModelCalls: e.MaxAttempts,
            MaxIterations: e.MaxAttempts,
        },
    }
    
    systemPrompt := `You are an assistant.
Use available tools to gather information.
If tools are unavailable or insufficient, answer from known facts or explain why you cannot complete the task.
Never invent information.`
    
    messages := []model.Message{
        {Role: model.RoleSystem, Content: systemPrompt},
        {Role: model.RoleUser, Content: userGoal},
    }
    
    result, err := runner.RunInput(ctx, model.ModelInput{Messages: messages})
    if err != nil {
        return nil, err
    }
    
    return &Response{
        Text:     result.Text,
        Outcome:  contract.OutcomeDegraded,
        Warnings: []contract.Warning{{
            Code:    "EMERGENCY_EXECUTION",
            Message: "Plan generation failed. Using emergency execution.",
        }},
    }, nil
}
```

## Configuration and controls

```go
// config.go
type StabilityConfig struct {
    // Enabled layers
    EnableRuleFixer      bool
    EnableSimplifier     bool
    EnableEmergency      bool
    
    // Retries per layer
    RuleFixerAttempts    int
    LLMRepairAttempts    int
    SimplificationLevels int
    
    // Fallback controls
    AllowPartialSuccess  bool
    AllowDegradedMode    bool
    
    // Budget controls
    MaxAgenticTools      int
    EmergencyToolLimit   int
}

func DefaultStabilityConfig() StabilityConfig {
    return StabilityConfig{
        EnableRuleFixer:      true,
        EnableSimplifier:     true,
        EnableEmergency:      true,
        RuleFixerAttempts:    1,
        LLMRepairAttempts:    1,  // Reduce to one attempt
        SimplificationLevels: 2,
        AllowPartialSuccess:  true,
        AllowDegradedMode:    true,
        MaxAgenticTools:      5,
        EmergencyToolLimit:   3,
    }
}

func WithStability(config StabilityConfig) Option {
    return func(c *config) error {
        c.stability = config
        return nil
    }
}
```

## Observability improvements

```go
// observe/stability_events.go
const (
    EventRuleFixerAttempt  = "stability.rule_fixer.attempt"
    EventRuleFixerSuccess  = "stability.rule_fixer.success"
    EventSimplificationStart = "stability.simplification.start"
    EventSimplificationSuccess = "stability.simplification.success"
    EventEmergencyExecution = "stability.emergency.start"
    EventDegradedSuccess    = "stability.degraded.success"
)

type StabilityMetrics struct {
    TotalRequests       int64
    PlannerSuccesses    int64
    RuleFixerUsages     int64
    SimplifierUsages    int64
    EmergencyUsages     int64
    FullSuccessRate     float64
    DegradedSuccessRate float64
}
```

## End-to-end execution

```go
// agent.go integrates all layers.
func (r *runtime) RunWithStability(ctx context.Context, req Request, opts ...RunOption) (*Response, error) {
    tools := r.registry.ModelSpecs()
    
    // Layer 1. Constraint-aware planning
    promptCtx := PromptContext{
        Tools:    tools,
        UserGoal: req.Input,
    }
    enhancedPrompt := BuildPlannerPrompt(promptCtx)
    
    planner := &ModelPlanner{
        Model:  r.cfg.model,
        Prompt: enhancedPrompt,
    }
    
    initialPlan, planErr := planner.Plan(ctx, req.Input, tools)
    
    // Layer 2. Rule-based repair
    if planErr != nil {
        ruleFixer := &RuleFixer{
            Rules: []FixRule{
                &SchemalessBindingFix{},
                &BudgetConflictFix{},
                &CircularDependencyFix{},
            },
        }
        
        for _, rule := range ruleFixer.Rules {
            if rule.Match(initialPlan, planErr) {
                fixed, applied, fixErr := rule.Apply(initialPlan, tools)
                if fixErr == nil && applied {
                    if err := fixed.Validate(); err == nil {
                        initialPlan = fixed
                        planErr = nil
                        break
                    }
                }
            }
        }
    }
    
    // Layer 3. LLM repair with targeted guidance
    if planErr != nil {
        var invalid *plan.StructuredOutputError
        if errors.As(planErr, &invalid) && invalid.Recoverable {
            repairPrompt := BuildRepairPrompt(initialPlan, planErr, tools)
            replanner := &ModelReplanner{
                Model:  r.cfg.model,
                Prompt: repairPrompt,
            }
            
            patch, repairErr := replanner.Replan(ctx, plan.Input{
                Original: initialPlan,
                Failure:  planErr.Error(),
                Tools:    tools,
            })
            
            if repairErr == nil {
                initialPlan, planErr = patch.Apply(initialPlan)
            }
        }
    }
    
    // Layer 4. Plan simplification
    if planErr != nil {
        simplifier := &Simplifier{
            MaxAgenticTools:       5,
            AllowPartialExecution: true,
        }
        
        simplified, simplifyErr := simplifier.SimplifyPlan(initialPlan, tools)
        if simplifyErr == nil {
            initialPlan = simplified
            planErr = nil
        }
    }
    
    // Layer 5. Emergency execution
    if planErr != nil {
        emergency := &EmergencyExecutor{
            AllowedTools: extractToolNames(tools),
            MaxAttempts:  3,
        }
        
        return emergency.Execute(ctx, req.Input, tools, r.cfg.model)
    }
    
    // Execute the plan normally.
    return r.executePlan(ctx, initialPlan, req, opts...)
}
```

## Configuration and controls

```go
// config.go
type StabilityConfig struct {
    // Enabled layers
    EnableRuleFixer      bool
    EnableSimplifier     bool
    EnableEmergency      bool
    
    // Retries per layer
    RuleFixerAttempts    int
    LLMRepairAttempts    int
    SimplificationLevels int
    
    // Fallback controls
    AllowPartialSuccess  bool
    AllowDegradedMode    bool
    
    // Budget controls
    MaxAgenticTools      int
    EmergencyToolLimit   int
}

func DefaultStabilityConfig() StabilityConfig {
    return StabilityConfig{
        EnableRuleFixer:      true,
        EnableSimplifier:     true,
        EnableEmergency:      true,
        RuleFixerAttempts:    1,
        LLMRepairAttempts:    1,
        SimplificationLevels: 2,
        AllowPartialSuccess:  true,
        AllowDegradedMode:    true,
        MaxAgenticTools:      5,
        EmergencyToolLimit:   3,
    }
}
```

## Implementation plan

### Phase 1. Infrastructure (1–2 days)

**Core components**
1. `plan/rule_fixer.go` implements the repair framework.
2. `plan/fixes/schemaless.go` handles missing schemas.
3. `plan/fixes/budget.go` corrects budgets.
4. `plan/prompt_builder.go` builds prompts dynamically.

**Acceptance requires** passing the missing-schema case and repairing over 70% of cases with rules.

### Phase 2. Fallback strategies (1–2 days)

**Fallback components**
1. `plan/simplifier.go` simplifies plans.
2. `plan/emergency.go` implements emergency execution.
3. Integrate both into the main flow in `agent.go`.

**Acceptance requires** overall success above 95%, including fallbacks.

### Phase 3. Integration testing (1 day)

**Coverage**
- Tool chains without schemas
- Complex budget constraints
- Dependency cycles
- End-to-end integration

**Acceptance requires** all tests to pass with less than 10% performance overhead.

## Success metrics

| Metric | Baseline | Target |
|------|------|------|
| Overall success | About 60% | >95% |
| Initial planning success | About 40% | >60% |
| Fallback execution rate | N/A | <15% |
| P95 latency increase | - | <20% |

## Summary

Layered recovery aims to increase overall success while preserving orchestration for complex tasks.

The design combines four measures.
- Constraint-aware prompts help prevent errors.
- Rules correct known patterns quickly.
- Fallback paths preserve basic functionality.
- Staged rollout limits deployment risk.
