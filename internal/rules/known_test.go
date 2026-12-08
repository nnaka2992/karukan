package rules_test

import (
	"fmt"
	"testing"

	"github.com/nnaka2992/karukan/internal/rules"
)

// The known answers about these rules from the prototype that tested the API
// specification, in order on one project.
func TestKnownAnswers(t *testing.T) {
	s := newScene(t)
	s.do("setup: A, B (B depends on A), Parent/Child, T", "200",
		mk("A", "v1", ""), mk("B", "v1", ""), dep("$B", "$A"), mk("Parent", "v1", ""), mk("Child", "v1", "$Parent"), mk("T", "v1", ""))
	s.do("start A", "200", tr("A", "ip"))
	s.do("S1a start B while A is running", "422 W4_DEPENDENCY 0 B A:ip", tr("B", "ip"))
	s.do("S1b A reports (pending and a wait)", "200", tr("A", "pd"), ow("A"))
	s.do("A completes with its wait still open", "422 W5_WAIT_NOT_BLOCKED 0 A", tr("A", "cp"))
	s.do("S1b A passes (close the wait, completed)", "200", cw("A", 0), tr("A", "cp"))
	s.do("close the same wait again", "422 WAIT_ALREADY_CLOSED 0 A", cw("A", 0))
	s.do("S1b start B", "200", tr("B", "ip"))
	s.do("S6a the child starts, the parent has not (no condition)", "200", tr("Child", "ip"))
	s.do("S6b the parent starts", "200", tr("Parent", "ip"))
	s.do("S3a cancel the parent alone", "422 W4_CHILD 0 Parent Child:ip", tr("Parent", "cx"))
	s.do("S3b cancel the parent and the child", "200", tr("Parent", "cx"), tr("Child", "cx"))
	s.do("start T", "200", tr("T", "ip"))
	s.do("S4 pending with no reason", "422 W5_BLOCKED_NO_REASON 0 T", tr("T", "pd"))
	s.do("S5 in_progress twice", "422 W2 0 T", tr("T", "ip"))
	s.do("B4 open a wait while running", "422 W5_WAIT_NOT_BLOCKED 0 T", ow("T"))
	s.do("setup: U, Tdep running", "200", mk("U", "v1", ""), mk("Tdep", "v1", ""), tr("$Tdep", "ip"))
	s.do("B1 a dependency added mid-work, no wait", "200", dep("Tdep", "U"), tr("Tdep", "pd"))
	s.do("U starts", "200", tr("U", "ip"))
	s.do("U reports", "200", tr("U", "pd"), ow("U"))
	s.do("B2 U completes without resuming Tdep", "422 W5_BLOCKED_NO_REASON 1 Tdep", cw("U", 0), tr("U", "cp"))
	s.do("B3 U completes and Tdep resumes", "200", cw("U", 0), tr("U", "cp"), tr("Tdep", "ip"))
	s.do("setup: Tmv pending with a wait", "200", mk("Tmv", "v1", ""), tr("$Tmv", "ip"))
	s.do("  ..", "200", tr("Tmv", "pd"), ow("Tmv"))
	s.do("V3 move to v2 and change a state that v2 has", "422 W3_STATE 0 Tmv, W5_WAIT_NOT_BLOCKED 0 Tmv", mv("Tmv", "v2", "ip"))
	s.do("V2 move to v2 keeping the state (renamed there)", "200", mv("Tmv", "v2", ""))
	s.do("V5 move back to v1", "422 W3_OLDER 0 Tmv", mv("Tmv", "v1", ""))
	s.do("setup: Trv in v1 running", "200", mk("Trv", "v1", ""), tr("$Trv", "ip"))
	s.do("V4 move Trv to v2", "200", mv("Trv", "v2", ""))
	s.do("V4 Trv to in_review", "200", tr("Trv", "rv"))
	s.do("V4a move to v3 without choosing a state", "422 STATE_REQUIRED 0 Trv", mv("Trv", "v3", ""))
	s.do("V4b move to v3 choosing in_progress", "200", mv("Trv", "v3", "ip"))
	s.do("setup: Parent2 and Child2 running in v1", "200",
		mk("Parent2", "v1", ""), mk("Child2", "v1", "$Parent2"), tr("$Parent2", "ip"), tr("$Child2", "ip"))
	s.do("V6 move the parent into the tighter v2", "422 W4_CHILD 0 Parent2 Child2:ip", mv("Parent2", "v2", ""))
	s.do("cycle", "422 CYCLE 2 $C1 $C2, CYCLE 3 $C2 $C1", mk("C1", "v1", ""), mk("C2", "v1", ""), dep("$C1", "$C2"), dep("$C2", "$C1"))
	s.do("setup: C1 depends on C2", "200", mk("C1", "v1", ""), mk("C2", "v1", ""), dep("$C1", "$C2"))
	s.do("add a dependency that is there", "422 DEP_ALTERNATION 0 C1 C2", dep("C1", "C2"))
	s.do("remove a dependency that is not there", "422 DEP_ALTERNATION 0 C2 C1", undep("C2", "C1"))
	s.do("remove", "200", undep("C1", "C2"))
	s.do("  .. then add again", "200", dep("C1", "C2"))
	s.do("depth limit 3 of v2: a fourth level", "422 DEPTH 3 $D4 $D3",
		mk("D1", "v2", ""), mk("D2", "v2", "$D1"), mk("D3", "v2", "$D2"), mk("D4", "v2", "$D3"))
	s.do("depth limit 3 of v2: a third level", "200", mk("D1", "v2", ""), mk("D2", "v2", "$D1"), mk("D3", "v2", "$D2"))
	s.do("sibling-only v3: a dependency on a non-sibling", "422 SIBLING 1 $S1 D3", mk("S1", "v3", "D1"), dep("$S1", "D3"))
	s.do("sibling-only v3: a dependency on a sibling", "200", mk("S1", "v3", "D1"), dep("$S1", "D2"))
}

// The prototype's known answers of agenda 2 (agenda.go): tasks of two
// workflows in one project, W4 and W5 by the related task's own version.
// Looking "finished" up in the checking task's version fails four of these
// rows, and leaves the project breaking W5 (the scene's oracle check).
func TestKnownAnswersAcrossWorkflows(t *testing.T) {
	s := newScene(t)
	s.do("create tasks of two workflows (Cb in bt under Pa in at)", "200",
		mk("Pa", "v1", ""), mk("Cb", "b1", "$Pa"), mk("Db", "v1", ""), mk("Eb", "b1", ""), dep("$Db", "$Eb"), mk("Fw", "v1", ""), mk("Gb", "b1", ""))
	s.do("Pa runs", "200", tr("Pa", "ip"))
	s.do("  .. and reports", "200", tr("Pa", "pd"), ow("Pa"))
	s.do("W4 child: Pa completes while Cb (b1) is todo", "422 W4_CHILD 1 Pa Cb:td", cw("Pa", 0), tr("Pa", "cp"))
	s.do("Cb starts", "200", tr("Cb", "dg"))
	s.do("  .. and finishes", "200", tr("Cb", "fi"))
	s.do("W4 child by the child's own version: Pa completes", "200", cw("Pa", 0), tr("Pa", "cp"))
	s.do("W4 dependency: Db starts while Eb (b1) is todo", "422 W4_DEPENDENCY 0 Db Eb:td", tr("Db", "ip"))
	s.do("Eb starts", "200", tr("Eb", "dg"))
	s.do("  .. and finishes", "200", tr("Eb", "fi"))
	s.do("W4 dependency by the dependency's own version: Db starts", "200", tr("Db", "ip"))
	s.do("Fw runs", "200", tr("Fw", "ip"))
	s.do("Fw waits for a new dependency Gb (b1, todo) without a wait", "200", dep("Fw", "Gb"), tr("Fw", "pd"))
	s.do("Gb starts", "200", tr("Gb", "dg"))
	s.do("W5 by the dependency's own version: Gb finishes, Fw stays", "422 W5_BLOCKED_NO_REASON 0 Fw", tr("Gb", "fi"))
	s.do("Gb finishes and Fw resumes", "200", tr("Gb", "fi"), tr("Fw", "ip"))
	s.do("move a bt task to b2 (Db still sees Eb finished)", "200", mv("Eb", "b2", ""))
}

// The same decision the other way round: review is finished in b3 and not
// in b2, so a lookup in the checking task's version (b3) would find a b2
// task in review finished.
func TestFinishedIsTheRelatedTasksOwnVersions(t *testing.T) {
	s := newScene(t)
	s.do("setup: R (b2) runs", "200", mk("R", "b2", ""), tr("$R", "dg"))
	s.do("  .. and is in review", "200", tr("R", "rw"))
	s.do("setup: H (b3) depends on R", "200", mk("H", "b3", ""), dep("$H", "R"))
	s.do("W4 dependency: H starts while R is in review in b2", "422 W4_DEPENDENCY 0 H R:rw", tr("H", "dg"))
	s.do("setup: K (b3) runs", "200", mk("K", "b3", ""), tr("$K", "dg"))
	s.do("W5: K holds for R, unfinished in b2", "200", dep("K", "R"), tr("K", "hd"))
	s.do("setup: Q (b3) runs with a child Qc (b2)", "200", mk("Q", "b3", ""), mk("Qc", "b2", "$Q"), tr("$Q", "dg"), tr("$Qc", "dg"))
	s.do("  .. in review", "200", tr("Qc", "rw"))
	s.do("W4 child: Q finishes while Qc is in review in b2", "422 W4_CHILD 0 Q Qc:rw", tr("Q", "fi"))
}

// A stopping violation is the call's only one: an earlier op's violation is
// dropped and the ops after it are not applied. VERSION_UNCHANGED comes
// before the state checks, and the state checks before W3_OLDER. These rows
// are the order's only independent check: the oracle's replay
// (world_test.go's write and move) restates it in the order ops.go has.
func TestStoppingViolations(t *testing.T) {
	s := newScene(t)
	s.do("setup", "200", mk("X", "v1", ""), mk("Y", "v2", ""), mk("Z", "v1", ""), tr("$Y", "ip"), tr("$Z", "ip"))
	s.do("  ..", "200", tr("Y", "rv"), tr("Z", "pd"), ow("Z"))
	s.do("  ..", "200", cw("Z", 0), tr("Z", "ip"))
	s.do("W2 before VERSION_UNCHANGED is dropped", "422 VERSION_UNCHANGED 1 Y", tr("X", "cp"), mv("Y", "v2", ""))
	s.do("ops after WAIT_ALREADY_CLOSED are not applied", "422 WAIT_ALREADY_CLOSED 1 Z", tr("X", "cp"), cw("Z", 0), dep("X", "X"))
	s.do("the same version with a state it lacks", "422 VERSION_UNCHANGED 1 Y", att(), mv("Y", "v2", "td"))
	s.do("an older version without the task's state", "422 STATE_REQUIRED 0 Y", mv("Y", "v1", ""))
	s.do("an older version, naming a state it lacks", "422 STATE_NOT_IN_VERSION 0 Y", mv("Y", "v1", "wn"))
	s.do("a newer version, naming a state of the other workflow", "422 STATE_NOT_IN_VERSION 0 X", mv("X", "v2", "dg"))
	s.do("a transition to a state of another version", "422 STATE_NOT_IN_VERSION 1 X", att(), tr("X", "rv"))
	s.do("a transition to a state of the other workflow", "422 STATE_NOT_IN_VERSION 0 X", tr("X", "dg"))
	s.do("a stop on a task the call creates", "422 VERSION_UNCHANGED 1 $N", mk("N", "v1", ""), mv("$N", "v1", ""))
	s.do("setup: Z waits again", "200", tr("Z", "pd"), ow("Z"))
	s.do("a wait closed twice in one call", "422 WAIT_ALREADY_CLOSED 1 Z", cw("Z", 1), cw("Z", 1))
}

// SIBLING reads the task's version when the dependency is added (oracle.sql's
// link_violations), not after the call's last op (the prototype).
func TestSiblingUsesTheVersionAtTheAdd(t *testing.T) {
	s := newScene(t)
	s.do("setup: P with children K1 (v1) and K2 (v3), N without a parent", "200",
		mk("P", "v1", ""), mk("K1", "v1", "$P"), mk("K2", "v3", "$P"), mk("N", "v1", ""))
	s.do("K1 moved to v3, then a dependency on a non-sibling", "422 SIBLING 1 K1 N", mv("K1", "v3", ""), dep("K1", "N"))
	s.do("the dependency added in v1, then K1 moved to v3", "200", dep("K1", "N"), mv("K1", "v3", ""))
	s.do("K2 adds one in v3, then moves to vi", "422 SIBLING 0 K2 N", dep("K2", "N"), mv("K2", "vi", ""))
	s.do("K2 moves to vi, then adds it", "200", mv("K2", "vi", ""), dep("K2", "N"))
	s.do("a sibling in sibling-only v3", "200", mk("K3", "v3", "P"), dep("$K3", "K1"))
}

// CYCLE is judged on the final dependency graph, for each add on a cycle.
func TestCycleOnTheFinalGraph(t *testing.T) {
	s := newScene(t)
	s.do("setup: X -> Y -> Z, and W", "200", mk("X", "v1", ""), mk("Y", "v1", ""), mk("Z", "v1", ""), mk("W", "v1", ""),
		dep("$X", "$Y"), dep("$Y", "$Z"))
	s.do("Z -> X closes X -> Y -> Z -> X", "422 CYCLE 0 Z X", dep("Z", "X"))
	s.do("a task on itself", "422 CYCLE 1 Y Y", att(), dep("Y", "Y"))
	s.do("closed and opened again in one call", "200", dep("Z", "X"), undep("X", "Y"))
	s.do("two adds close one cycle: both are on it", "422 CYCLE 0 X W, CYCLE 1 W Y", dep("X", "W"), dep("W", "Y"))
	s.do("an add beside the cycle is not", "422 CYCLE 1 X Y", dep("W", "Z"), dep("X", "Y"))
}

// An op's own violation names that op, wherever it is in the call.
func TestOpOfEachOpsOwnRules(t *testing.T) {
	s := newScene(t)
	s.do("setup", "200", mk("A", "v1", ""), tr("$A", "ip"), mk("M", "v1", ""), mk("P", "v2", ""), mk("R", "v2", ""), tr("$R", "ip"),
		mk("C1", "v1", ""), mk("C2", "v1", ""), dep("$C1", "$C2"))
	s.do("  ..", "200", tr("R", "rv"))
	s.do("W2", "422 W2 1 A", att(), tr("A", "ip"), att())
	s.do("W3_OLDER", "422 W3_OLDER 1 P", att(), mv("P", "v1", ""), att())
	s.do("W3_STATE", "422 W3_STATE 1 M", att(), mv("M", "v2", "ip"), att())
	s.do("STATE_REQUIRED", "422 STATE_REQUIRED 1 R", att(), mv("R", "v3", ""), att())
	s.do("STATE_NOT_IN_VERSION of a move", "422 STATE_NOT_IN_VERSION 1 M", att(), mv("M", "v2", "dg"), att())
	s.do("DEP_ALTERNATION of an add", "422 DEP_ALTERNATION 1 C1 C2", att(), dep("C1", "C2"), att())
	s.do("DEP_ALTERNATION of a remove", "422 DEP_ALTERNATION 1 C2 C1", att(), undep("C2", "C1"), att())
}

// W4 and W5 name the last op that wrote a row of the task or a related task
// (for W5_BLOCKED_NO_REASON, every dependency); attach_documents writes none.
func TestOpOfTheFinalStateRules(t *testing.T) {
	s := newScene(t)
	s.do("setup: Y (b1) finishes", "200", mk("Y", "b1", ""), tr("$Y", "dg"))
	s.do("  ..", "200", tr("Y", "fi"))
	s.do("  .. X depends on Y", "200", mk("X", "v1", ""), dep("$X", "Y"))
	s.do("the related task's op, after the task's", "422 W4_DEPENDENCY 2 X Y:dg", tr("X", "ip"), att(), tr("Y", "dg"), att())
	s.do("the task's op, after the related task's", "422 W4_DEPENDENCY 2 X Y:dg", tr("Y", "dg"), att(), tr("X", "ip"), att())
	s.do("setup: T pending with a wait", "200", mk("T", "v1", ""), tr("$T", "ip"))
	s.do("  ..", "200", tr("T", "pd"), ow("T"))
	s.do("  .. and two running dependencies", "200", mk("D1", "b1", ""), tr("$D1", "dg"), mk("D2", "b1", ""), tr("$D2", "dg"),
		dep("T", "$D1"), dep("T", "$D2"))
	s.do("W5_BLOCKED_NO_REASON: the last op of the task and all its dependencies", "422 W5_BLOCKED_NO_REASON 2 T",
		tr("D1", "fi"), cw("T", 0), tr("D2", "fi"), att())
	s.do("W5_WAIT_NOT_BLOCKED: the open_wait", "422 W5_WAIT_NOT_BLOCKED 1 X", att(), ow("X"), att())
	s.do("setup: P (v2) runs, a condition on its children", "200", mk("P", "v2", ""), tr("$P", "ip"))
	s.do("W4_CHILD: the child's create_task", "422 W4_CHILD 1 P $C:ns", att(), mk("C", "v1", "P"), att())
	s.do("two violations of one op, by related task", "422 W4_DEPENDENCY 1 T D1:dg, W4_DEPENDENCY 1 T D2:dg",
		tr("T", "ip"), cw("T", 0))
}

// W3_OLDER orders version ids as PostgreSQL orders uuid: byte by byte,
// unsigned, over all 16 bytes. In each pair the second is newer, though a
// signed byte, or the decimal text of the bytes, puts it first.
func TestW3OlderOrdersIDsAsPostgreSQL(t *testing.T) {
	pairs := [][2]rules.ID{
		{{0x01, 0x9a, 15: 0x7f}, {0x01, 0x9a, 15: 0x80}},
		{{0x01, 0x9a, 6: 9}, {0x01, 0x9a, 6: 10}},
	}
	if int8(pairs[0][0][15]) < int8(pairs[0][1][15]) || fmt.Sprint(pairs[1][0]) < fmt.Sprint(pairs[1][1]) {
		t.Fatal("the pairs do not disagree with a signed byte or the decimal text")
	}
	state := stateIDs["ns"]
	version := rules.Version{Initial: state, States: map[rules.ID]bool{state: true}}
	task := rules.TaskKey{ID: rules.ID{0x01, 0x9b, 15: 1}}
	for _, p := range pairs {
		defs := rules.Definitions{p[0]: version, p[1]: version}
		for i, want := range []int{0, 1} {
			from, to := p[i], p[1-i]
			project := rules.Project{task: {Version: from, State: state}}
			got := rules.Apply(defs, project, []rules.Op{rules.MoveVersion{Task: task, Version: to}}).Violations
			if len(got) != want || (want == 1 && got[0] != rules.Violation{Rule: rules.W3Older, Task: task}) {
				t.Errorf("move from %x to %x: %v", from, to, got)
			}
		}
	}
}

// The WIP rows of the prototype (wipexp.go, cmdWipKnown), without the limits:
// the delta and the op of each call.
func TestWIPKnownAnswers(t *testing.T) {
	s := newScene(t)
	s.wip("create A (v1, not_started): not counted", "200", 0, -1, mk("A", "v1", ""))
	s.wip("A to in_progress, counted in v1", "200", 1, 0, tr("A", "ip"))
	s.wip("create B, C, D", "200", 0, -1, mk("B", "v1", ""), mk("C", "v1", ""), mk("D", "v1", ""))
	s.wip("a task created in vi, whose initial state is counted", "200", 1, 0, mk("Vi", "vi", ""))
	s.wip("created in v1 and moved to in_progress: the transition raises", "200", 1, 1, mk("N", "v1", ""), tr("$N", "ip"))
	s.wip("net zero: A leaves, B enters", "200", 0, -1, tr("A", "ns"), tr("B", "ip"))
	s.wip("lowering: B leaves", "200", -1, -1, tr("B", "ns"))
	s.wip("F (v1) to in_progress", "200", 1, 1, mk("F", "v1", ""), tr("$F", "ip"))
	s.wip("F to pending with a wait: pending is not counted in v1", "200", -1, -1, tr("F", "pd"), ow("F"))
	s.wip("move F to v3, where pending is counted", "200", 1, 0, mv("F", "v3", ""))
	s.wip("G (v2) to in_progress", "200", 1, 1, mk("G", "v2", ""), tr("$G", "ip"))
	s.wip("G to in_review, counted in v2 too", "200", 0, -1, tr("G", "rv"))
	s.wip("move G from v2 in_review to v3 in_progress: counted before and after", "200", 0, -1, mv("G", "v3", "ip"))
	s.wip("X and its child Y in vi: both counted", "200", 2, 1, mk("X", "vi", ""), mk("Y", "vi", "$X"))
	s.wip("Y and X cancelled", "200", -2, -1, tr("Y", "cx"), tr("X", "cx"))
	s.wip("the raising op, then one counted before and after, one counted neither", "200", 1, 0,
		tr("C", "ip"), mv("G", "vi", ""), tr("D", "cx"))
	s.wip("created counted, then moved to another counted state: the later op", "200", 1, 1, mk("V", "vi", ""), tr("$V", "pd"), ow("$V"))
	s.wip("the last raising op, not the last op", "200", 2, 1, tr("A", "ip"), tr("B", "ip"), att())
	s.wip("a rejected call has its delta", "422 W4_DEPENDENCY 2 $E F:pd", 1, 1, mk("E", "v1", ""), tr("$E", "ip"), dep("$E", "F"))
	s.wip("a stopped call has none", "422 VERSION_UNCHANGED 1 X", 0, -1, tr("A", "ns"), mv("X", "vi", ""))
}
