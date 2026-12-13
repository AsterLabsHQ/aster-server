package archmap

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type goContextEdge struct{ from, to string }

type goEdgeSummary struct {
	calls, types, dispatches int
}

func (a goAnalysis) write(output io.Writer, baseline string) error {
	var report bytes.Buffer
	fmt.Fprint(&report, "# Go 源码依赖测绘\n\n")
	fmt.Fprintf(&report, "冻结提交 `%s`。用 `go run ./cmd/archmap -out docs/arch` 重新生成。\n\n", baseline)
	fmt.Fprint(&report, "`go/packages` 以 Linux amd64、CGO 关闭的生产构建载入 `internal/store` 和 `internal/api` 的 AST、符号与类型信息。按目标上下文划分文件和声明，混合文件可覆盖到声明。`composition` 表示组装、跨域旧模型或尚须在迁移时逐个拆分的共享入口。\n\n")
	fmt.Fprint(&report, "调用记录来自静态解析的函数、方法、泛型实例化和 `api.Store` 端口。端口调用指向当前 `*store.Store` 组合实现，作为契约依赖单列。具名类型引用单列，强连通分量只纳入调用边。其他运行时函数值、反射和接口多态需要运行时追踪。文件和行号指向冻结源码。\n\n")
	fmt.Fprintf(&report, "共 **%d** 个生产 Go 文件，**%d** 个包级声明，**%d** 组跨上下文或 API/Store 边界引用。\n\n", len(a.files), len(a.symbols), len(a.references))
	a.writeContextEdges(&report)
	a.writeCycles(&report)
	a.writeFileInventory(&report)
	a.writeReferences(&report)
	_, err := output.Write(report.Bytes())
	return err
}

func (a goAnalysis) writeContextEdges(report *bytes.Buffer) {
	edges := make(map[goContextEdge]goEdgeSummary)
	for ref, occurrences := range a.references {
		edge := goContextEdge{a.symbols[ref.from].context, a.symbols[ref.to].context}
		summary := edges[edge]
		switch ref.kind {
		case "类型":
			summary.types += len(occurrences)
		case "Store 接口":
			summary.dispatches += len(occurrences)
		default:
			summary.calls += len(occurrences)
		}
		edges[edge] = summary
	}
	keys := slices.SortedFunc(maps.Keys(edges), func(left, right goContextEdge) int {
		if order := cmp.Compare(left.from, right.from); order != 0 {
			return order
		}
		return cmp.Compare(left.to, right.to)
	})
	fmt.Fprint(report, "## 上下文依赖\n\n")
	fmt.Fprint(report, "| 调用方 | 所属目标上下文 | 直接调用次数 | Store 接口调用次数 | 类型引用次数 |\n|---|---|---:|---:|---:|\n")
	for _, key := range keys {
		summary := edges[key]
		fmt.Fprintf(report, "| %s | %s | %d | %d | %d |\n", key.from, key.to, summary.calls, summary.dispatches, summary.types)
	}
	fmt.Fprintln(report)
}

func (a goAnalysis) writeCycles(report *bytes.Buffer) {
	contexts := make(map[string]map[string]struct{})
	for source, targets := range a.calls {
		from := a.symbols[source].context
		for target := range targets {
			to := a.symbols[target].context
			if to == from {
				continue
			}
			if contexts[from] == nil {
				contexts[from] = make(map[string]struct{})
			}
			contexts[from][to] = struct{}{}
		}
	}
	fmt.Fprint(report, "## 调用强连通分量\n\n")
	fmt.Fprint(report, "### 上下文层\n\n")
	contextCycles := goStrongComponents(contexts, cmp.Compare[string])
	if len(contextCycles) == 0 {
		fmt.Fprint(report, "跨上下文调用图中未发现强连通环。\n\n")
	}
	for _, names := range contextCycles {
		fmt.Fprintf(report, "- %s\n", strings.Join(names, "、"))
	}
	fmt.Fprint(report, "\n上下文层的聚合环说明拆包前要明确连接方向。同一分量中的反向路径可能属于不同调用链。\n\n")
	fmt.Fprint(report, "### 具体符号层\n\n")
	var symbolCycles [][]goSymbolKey
	for _, keys := range goStrongComponents(a.calls, goCompareSymbolKeys) {
		if slices.ContainsFunc(keys, func(key goSymbolKey) bool {
			return a.symbols[key].context != a.symbols[keys[0]].context
		}) {
			symbolCycles = append(symbolCycles, keys)
		}
	}
	if len(symbolCycles) == 0 {
		fmt.Fprint(report, "静态调用边中未发现跨上下文的具体递归调用环。\n\n")
	}
	for _, keys := range symbolCycles {
		var links []string
		for _, key := range keys {
			symbol := a.symbols[key]
			links = append(links, fmt.Sprintf("[`%s`](../../%s#L%d)", symbol.name(), symbol.source, symbol.line))
		}
		fmt.Fprintf(report, "- %s\n", strings.Join(links, "、"))
	}
	fmt.Fprint(report, "\n### 拆分顺序\n\n")
	fmt.Fprint(report, "1. 把 `authz` 的工作项行、字段权限谓词收拢到共享内核。查询层读取定义、成员与字段事实，业务域继续拥有事实写入。\n")
	fmt.Fprint(report, "2. `definition` 提供不可变发布版本读契约。涉及工作项迁移、交付物或节点处理的跨域命令由 `usecase` 在同一事务内编排。\n")
	fmt.Fprint(report, "3. `workitem`、`planning`、`review` 的写操作返回本域结果，完成节点与提评审问题共享同一门禁锁点。跨项目、跨空间协调由显式用例分配写入顺序。\n")
	fmt.Fprint(report, "4. 将 `automation`、`notification`、`search`、`openplatform` 的回调拆成事务内必需命令与提交后事件消费。事件契约、可见性和消费者水位分别签收，先证明提交顺序再收窄项目锁。\n")
	fmt.Fprint(report, "5. 先从节假日配置验证 API 窄端口、归属表和导入 CLI。将 `platform_holiday_calendars` 作为排期领域的参考数据，平台包只提供技术设施，管理员校验由身份授权保有。\n\n")
	fmt.Fprint(report, "**交付物递归。** `planning` 生成一个交付物后再次进入 `workitem` 完成创建，随后可能再次生成后代。将调度移到同一个创建用例，`planning` 返回生成指令并持有绑定记录，`workitem` 提供创建操作。保留深度优先顺序、200 个共享预算、普通创建授权、同事务保存点和事件顺序。 [交付物生成](../../internal/store/record_plan_deliverable_generation.go#L41) · [完成创建](../../internal/store/records.go#L575)\n\n")
	fmt.Fprint(report, "**复合字段校验。** 配置已禁止复合、附件和公式子字段。将标量快照值校验作为纯规则供根字段与复合行复用，配置域检查定义，工作项域持有值操作。保留已存快照解码及当前错误语义并复跑现有字段测试。 [子字段约束](../../internal/store/compound_field.go#L88) · [值校验](../../internal/store/record_field_values.go#L21)\n\n")
}

func (a goAnalysis) writeFileInventory(report *bytes.Buffer) {
	fmt.Fprint(report, "## 文件与声明归属\n\n")
	fmt.Fprint(report, "| 冻结基线文件 | 默认上下文 | 声明数 | 补充归属 |\n|---|---|---:|---|\n")
	for _, file := range slices.Sorted(maps.Keys(a.files)) {
		keys := a.files[file]
		owner := goFileContext(file)
		var overrides []string
		for _, key := range keys {
			decl := a.symbols[key]
			if decl.context != owner {
				overrides = append(overrides, fmt.Sprintf("[`%s`](../../%s#L%d) → %s", key.name, file, decl.line, decl.context))
			}
		}
		fmt.Fprintf(report, "| [%s](../../%s) | %s | %d | %s |\n", file, file, owner, len(keys), strings.Join(overrides, "、"))
	}
	fmt.Fprintln(report)
}

func (a goAnalysis) writeReferences(report *bytes.Buffer) {
	fmt.Fprint(report, "## 跨边界符号引用明细\n\n")
	fmt.Fprint(report, "按起点、关系和目标上下文分组。括号中的数字是起点文件内的引用行，链接打开起点和目标的声明。\n\n")
	refs := slices.SortedFunc(maps.Keys(a.references), func(left, right goReference) int {
		if order := goCompareSymbolKeys(left.from, right.from); order != 0 {
			return order
		}
		if order := cmp.Compare(left.kind, right.kind); order != 0 {
			return order
		}
		if order := cmp.Compare(a.symbols[left.to].context, a.symbols[right.to].context); order != 0 {
			return order
		}
		return goCompareSymbolKeys(left.to, right.to)
	})
	linkIDs := make(map[goSymbolKey]int)
	var linkTargets []goSymbolKey
	var previous goReference
	for index, ref := range refs {
		source, target := a.symbols[ref.from], a.symbols[ref.to]
		if index == 0 || ref.from != previous.from {
			fmt.Fprintf(report, "\n- [`%s`](../../%s#L%d) · %s", source.name(), source.source, source.line, source.context)
		}
		if index == 0 || ref.from != previous.from || ref.kind != previous.kind || target.context != a.symbols[previous.to].context {
			fmt.Fprintf(report, "\n  - %s → %s · ", ref.kind, target.context)
		} else {
			fmt.Fprint(report, "、")
		}
		if _, exists := linkIDs[ref.to]; !exists {
			linkTargets = append(linkTargets, ref.to)
			linkIDs[ref.to] = len(linkTargets)
		}
		fmt.Fprintf(report, "[`%s`][g%d] (", target.name(), linkIDs[ref.to])
		for i, line := range a.references[ref] {
			if i != 0 {
				fmt.Fprint(report, ",")
			}
			fmt.Fprint(report, strconv.Itoa(line))
		}
		fmt.Fprint(report, ")")
		previous = ref
	}
	fmt.Fprint(report, "\n\n")
	for num, key := range linkTargets {
		target := a.symbols[key]
		fmt.Fprintf(report, "[g%d]: ../../%s#L%d\n", num+1, target.source, target.line)
	}
}

func goCompareSymbolKeys(left, right goSymbolKey) int {
	if order := cmp.Compare(left.packagePath, right.packagePath); order != 0 {
		return order
	}
	if order := cmp.Compare(left.receiver, right.receiver); order != 0 {
		return order
	}
	return cmp.Compare(left.name, right.name)
}

func goStrongComponents[Node comparable](graph map[Node]map[Node]struct{}, compare func(Node, Node) int) [][]Node {
	index := make(map[Node]int)
	low := make(map[Node]int)
	onStack := make(map[Node]bool)
	var stack []Node
	var components [][]Node
	var visit func(Node)
	visit = func(node Node) {
		index[node] = len(index) + 1
		low[node] = index[node]
		stack = append(stack, node)
		onStack[node] = true
		for _, next := range slices.SortedFunc(maps.Keys(graph[node]), compare) {
			if index[next] == 0 {
				visit(next)
				low[node] = min(low[node], low[next])
			} else if onStack[next] {
				low[node] = min(low[node], index[next])
			}
		}
		if low[node] != index[node] {
			return
		}
		var component []Node
		for {
			last := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[last] = false
			component = append(component, last)
			if last == node {
				break
			}
		}
		if len(component) > 1 {
			slices.SortFunc(component, compare)
			components = append(components, component)
		}
	}
	for _, node := range slices.SortedFunc(maps.Keys(graph), compare) {
		if index[node] == 0 {
			visit(node)
		}
	}
	slices.SortFunc(components, func(left, right []Node) int { return compare(left[0], right[0]) })
	return components
}
