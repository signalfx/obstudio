from __future__ import annotations

import copy
import json
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path, PurePosixPath, PureWindowsPath
from html.parser import HTMLParser
from types import SimpleNamespace
from unittest import mock

from observe_report_fixtures import *


class OrganizationReportTest(unittest.TestCase):
    @unittest.skipUnless(shutil.which("node"), "node is required for report interaction tests")
    def test_browser_preserves_explicit_and_dependency_selection_blockers(self) -> None:
        raw = self.organization_report()
        organization_id = raw["organization_rules"]["auditFindings"][0]["id"]
        raw["organization_rules"]["auditFindings"][0]["selection_blocked_reason"] = "Owner review is required"
        raw["findings"][1]["dependencies"] = [organization_id]
        report = MODULE.normalize_audit_report(raw)
        self.assertFalse(MODULE.finding_selection_eligibility(report, "OTEL-002")["selectable"])
        rendered = MODULE.render_html(report, MODULE.empty_selection(report))
        eligibility = rendered[rendered.index("function selectedDecisionOption("):rendered.index("function sourceHtml(")]
        result = run_report_javascript(report, rendered, 'const selectionEligibility = {}; const byId = new Map(REPORT.findings.map(finding => [finding.id, finding]));\n' + eligibility + '\nObject.assign(result, {org: selectionEligibility[' + json.dumps(organization_id) + '], dependent: selectionEligibility["OTEL-002"]});')
        self.assertFalse(result["org"]["selectable"])
        self.assertEqual(result["org"]["reason"], "Owner review is required")
        self.assertFalse(result["dependent"]["selectable"])
        self.assertIn(organization_id, result["dependent"]["blockers"])

    def test_unavailable_dependency_does_not_break_default_selection_or_rendering(self) -> None:
        for state in ("unanswered", "rejected", "deferred"):
            with self.subTest(state=state):
                raw = sample_decision_branch_report() if state == "unanswered" else sample_report()
                raw["organization_rules"] = self.organization_report()["organization_rules"]
                organization_id = raw["organization_rules"]["auditFindings"][0]["id"]
                raw["organization_rules"]["auditFindings"][0]["dependencies"] = ["OTEL-001"]
                raw["organization_rules"]["default_selected_ids"] = [organization_id]
                if state == "unanswered":
                    raw["findings"][0]["decision_options"][0]["unlocks"].append(organization_id)
                else:
                    raw["findings"][0]["status"] = state
                report = MODULE.normalize_audit_report(raw)
                selected = MODULE.load_selection(None, report)
                self.assertNotIn(organization_id, selected["approved_ids"])
                self.assertIn(organization_id, MODULE.render_html(report, selected, selection_is_explicit=False))

    def test_dependencies_use_the_combined_organization_and_otel_graph(self) -> None:
        for direction in ("organization-to-otel", "otel-to-organization", "undefined", "cycle", "undefined-scenario"):
            with self.subTest(direction=direction):
                raw = self.organization_report()
                org = raw["organization_rules"]["auditFindings"][0]
                ordinary = raw["findings"][0]
                if direction in ("organization-to-otel", "cycle"):
                    org["dependencies"] = [ordinary["id"]]
                if direction in ("otel-to-organization", "cycle"):
                    ordinary["dependencies"] = [org["id"]]
                if direction == "undefined":
                    org["dependencies"] = ["ORG-missing"]
                if direction == "undefined-scenario":
                    org["verification_scenarios"] = ["missing-scenario"]
                if direction in ("undefined", "cycle", "undefined-scenario"):
                    with self.assertRaises(MODULE.ReportError):
                        MODULE.normalize_audit_report(raw)
                else:
                    report = MODULE.normalize_audit_report(raw)
                    requested = org["id"] if direction == "organization-to-otel" else ordinary["id"]
                    selected = MODULE.dependency_closure(report, [requested])
                    self.assertIn(org["id"], selected)
                    self.assertIn(ordinary["id"], selected)

    def test_finalize_audit_preserves_saved_selection_over_organization_defaults(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            audit = root / "otel-audit.json"
            output = root / "otel.html"
            raw = self.grouped_organization_report()
            report = MODULE.normalize_audit_report(raw)
            raw["review_selection"] = {
                "schema_version": 1, "kind": "otel-selection",
                "audit_id": report["meta"]["audit_id"],
                "audit_sha256": MODULE.audit_digest(report),
                "requested_ids": ["OTEL-001"], "approved_ids": ["OTEL-001"],
            }
            audit.write_text(json.dumps(raw))
            before = audit.read_bytes()
            args = MODULE.build_parser().parse_args([
                "finalize-audit", str(audit), "--html", str(output), "--repo-root", str(root),
            ])
            with (
                mock.patch.object(MODULE, "start_or_reuse_report_server", return_value={"url": "http://127.0.0.1:1234/otel.html"}),
                mock.patch("builtins.print"),
            ):
                self.assertEqual(MODULE.cmd_finalize_audit(args), 0)
            html = output.read_text()
            self.assertIn('"requested_ids":["OTEL-001"]', html)
            self.assertIn('"approved_ids":["OTEL-001"]', html)
            self.assertEqual(audit.read_bytes(), before)

    def organization_report(self) -> dict[str, object]:
        data = sample_report()
        row = copy.deepcopy(data["findings"][0])
        row.update(id="ORG-rule-route", finding_group="organization-rules", organization_rule_id="R1", title="R1 · GET /checkout", area="Organization rule ORG-rule-route", dependencies=[])
        data["organization_rules"] = {
            "rulesHash": "rules-a", "codeHash": "code-a", "auditFindings": [row],
            "findings": [{"id": row["id"], "selected": True, "status": "proposed"}],
        }
        return data

    def test_written_requirement_source_review_keeps_runtime_proof_separate(self) -> None:
        for variant in ("written", "typed", "telemetry", "unmapped", "full-runtime", "trace-id", "no-command", "no-evidence"):
            with self.subTest(variant=variant):
                raw = self.organization_report()
                finding = raw["organization_rules"]["auditFindings"][0]
                finding.update(id="ORG-G-R1", verification_scenarios=["org.check.review"])
                raw["organization_rules"]["default_selected_ids"] = [finding["id"]]
                raw["organization_rules"]["ruleDefinitions"] = [{"id":"R1", "description":"Redact credentials", "definition":{"id":"R1", "text":"Redact credentials"}}]
                if variant == "typed":
                    raw["organization_rules"]["ruleDefinitions"][0]["definition"] = {"id":"R1", "check":{"type":"log.required"}}
                scenario = copy.deepcopy(raw["verification"]["scenarios"][0])
                scenario.update(id="org.check.review", proof_level="focused call-site")
                if variant == "full-runtime":
                    scenario["proof_level"] = "full runtime"
                raw["verification"]["scenarios"].append(scenario)
                if variant == "unmapped":
                    finding["verification_scenarios"] = [raw["verification"]["scenarios"][0]["id"]]
                report = MODULE.normalize_audit_report(raw)
                digest = MODULE.audit_digest(report)
                selection = MODULE.load_selection(None, report)
                implementation = sample_instrumentation(report, digest, selection)
                implementation["findings"][0]["id"] = finding["id"]
                implementation["findings"][0]["telemetry_changes"] = []
                if variant == "telemetry":
                    item = sample_instrumentation(report, digest, selection)["findings"][0]["telemetry_changes"][0]
                    item["id"] = finding["id"] + ".span"
                    item["verification_scenarios"] = ["org.check.review"]
                    implementation["findings"][0]["telemetry_changes"] = [item]
                implementation = MODULE.normalize_instrumentation(implementation, report, selection)
                verification = sample_verify(report, digest, MODULE.instrumentation_digest(implementation))
                verification["meta"]["result"] = "Pass"
                row = verification["findings"][0]
                row.update(id=finding["id"], status="working", item_results=[], remaining=[])
                proof = row["scenarios"][0]
                proof.update(id="org.check.review", status="working", commands=["review final source"], evidence=[".observe/evidence/source-review.txt"], observed_telemetry=[], product_validation=[], trace_ids=[], proof_mode="static", visibility="not_applicable")
                if variant == "no-command":
                    proof["commands"] = []
                if variant == "no-evidence":
                    proof["evidence"] = []
                if variant == "trace-id":
                    proof["trace_ids"] = ["unverified-trace"]
                if variant == "written":
                    result = MODULE.normalize_verify(verification, report, selection, implementation)
                    self.assertEqual(result["findings"][0]["status"], "working")
                    self.assertEqual(result["findings"][0]["scenarios"][0]["observed_telemetry"], [])
                else:
                    with self.assertRaises(MODULE.ReportError):
                        MODULE.normalize_verify(verification, report, selection, implementation)


    def grouped_organization_report(self) -> dict[str, object]:
        data = self.organization_report()
        org = data["organization_rules"]
        org["version"] = 2
        finding = org["auditFindings"][0]
        finding.update(id="ORG-shared-entry", title="Organization span attributes need changes", gap="The shared entry handler sets no deployment attributes", organization_rule_ids=["R1", "R2"], organization_targets=["one", "two", "three"])
        org["findings"] = [{"id": f"check-{rule}-{target}", "groupId": finding["id"], "status":"missing", "selected":True} for rule in ("R1", "R2") for target in ("one", "two", "three")]
        org["coverage"] = [{"ruleId":rule,"target":{"id":target},"case":"success","status":"missing","reason":"Shared entry attributes are absent"} for rule in ("R1", "R2") for target in ("one", "two", "three")]
        org["coverage"].extend([
            {"ruleId":"R3","target":{"id":"one"},"status":"covered","reason":"Source wiring exists"},
            {"ruleId":"R4","target":{"id":"one"},"status":"not_assessed","reason":"External configuration is unavailable"},
        ])
        return data


    def test_grouped_organization_selection_keeps_rule_and_target_membership(self) -> None:
        raw = self.grouped_organization_report()
        report = MODULE.normalize_audit_report(raw)
        rows = [row for row in report["findings"] if row.get("finding_group") == "organization-rules"]
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]["organization_rule_ids"], ["R1", "R2"])
        self.assertEqual(rows[0]["organization_targets"], ["one", "three", "two"])
        self.assertEqual(report["organization_rules"]["default_selected_ids"], ["ORG-shared-entry"])
        self.assertEqual(len(report["organization_rules"]["coverage"]), 8)
        again = MODULE.normalize_audit_report(report)
        self.assertEqual(report, again)
        raw["organization_rules"]["coverage"][-1]["status"] = "PASS"
        with self.assertRaises(MODULE.ReportError):
            MODULE.normalize_audit_report(raw)


    def test_executed_renderer_separates_source_gaps_from_coverage_and_otel(self) -> None:
        raw = self.grouped_organization_report()
        raw["organization_rules"]["discovery"] = {"complete": False, "limitations": ["Generated routes remain unresolved"]}
        report = MODULE.normalize_audit_report(raw)
        self.assertEqual(report, MODULE.normalize_audit_report(report))
        rendered = MODULE.render_html(report, MODULE.empty_selection(report))
        source = rendered[rendered.index("function renderCards() {"):rendered.index("function orderedSelection()")]
        script = r'''
const fs=require('node:fs'),vm=require('node:vm');const data=JSON.parse(fs.readFileSync(0,'utf8'));
const output={innerHTML:''};const c={REPORT:data.report,DISPLAY_FINDINGS:data.report.findings,renderFindingCard:f=>`<article data-id="${f.id}"></article>`,esc:x=>String(x??'').replaceAll('<','&lt;'),document:{getElementById:id=>id==="cards"?output:null},syncFindingSelectionState:()=>{}};
vm.runInNewContext(data.source+';renderCards();',c);process.stdout.write(output.innerHTML);
'''
        result = subprocess.run(["node", "-e", script], input=json.dumps({"source":source,"report":report}), text=True, capture_output=True, check=True)
        html = result.stdout
        self.assertEqual(html.count('data-id="ORG-shared-entry"'), 1)
        self.assertLess(html.index('Organization gaps'), html.index('OpenTelemetry gaps'))
        self.assertIn('grouped by source; each group is ordered by priority', rendered)
        self.assertLess(html.index('data-id="ORG-shared-entry"'), html.index('OpenTelemetry gaps'))
        self.assertGreater(html.index('data-id="OTEL-001"'), html.index('OpenTelemetry gaps'))
        self.assertIn('Source covered: 1', html)
        self.assertIn('Needs assessment: 1', html)
        self.assertNotIn('data-id="R3"', html)
        self.assertNotIn('data-id="R4"', html)
        self.assertNotIn('not yet been verified', html)
        self.assertIn('Application discovery is incomplete', html)
        self.assertIn('Full rule coverage remains unfinished', html)
        self.assertIn('Generated routes remain unresolved', html)


    def test_agent_destination_stays_in_agent_section_with_organization_gaps(self) -> None:
        class Slots(HTMLParser):
            def __init__(self) -> None:
                super().__init__()
                self.sections = []
                self.slots = []

            def handle_starttag(self, tag, attrs) -> None:
                attrs = dict(attrs)
                if tag == "section":
                    self.sections.append(attrs.get("aria-labelledby"))
                if attrs.get("id") == "ao-target-slot":
                    self.slots.append(self.sections[-1] if self.sections else None)

            def handle_endtag(self, tag) -> None:
                if tag == "section":
                    self.sections.pop()

        for organization in (False, True):
            with self.subTest(organization=organization):
                raw = self.grouped_organization_report() if organization else sample_report()
                agent = sample_splunk_agent_observability_report()
                raw["findings"].extend(agent["findings"][2:])
                raw["signal_flow"] = agent["signal_flow"]
                report = MODULE.normalize_audit_report(raw)
                rendered = MODULE.render_html(report, MODULE.empty_selection(report))
                source = rendered[rendered.index("function renderCards() {"):rendered.index("function orderedSelection()")]
                script = r'''const fs=require('node:fs'),vm=require('node:vm');
const data=JSON.parse(fs.readFileSync(0,'utf8')),cards={innerHTML:''},controls={id:'controls'};let attached=false;
const context={REPORT:data.report,DISPLAY_FINDINGS:data.report.findings,renderFindingCard:f=>`<article data-id="${f.id}"></article>`,esc:x=>String(x??'').replaceAll('<','&lt;'),syncFindingSelectionState:()=>{},document:{getElementById:id=>id==='cards'?cards:id==='ao-target-controls'?controls:id==='ao-target-slot'?{append:child=>{attached=child===controls}}:null}};
vm.runInNewContext(data.source+';renderCards();',context);process.stdout.write(JSON.stringify({html:cards.innerHTML,attached}));'''
                result = subprocess.run(["node", "-e", script], input=json.dumps({"source": source, "report": report}), text=True, capture_output=True, check=True)
                output = json.loads(result.stdout)
                parser = Slots()
                parser.feed(output["html"])
                self.assertEqual(parser.slots, ["splunk-agent-observability-findings-heading"])
                self.assertTrue(output["attached"])
                self.assertIn('data-id="AO-001"', output["html"])
                self.assertIn('data-id="OTEL-001"', output["html"])


    def test_discovery_state_rejects_non_boolean_completeness(self) -> None:
        raw = self.grouped_organization_report()
        raw["organization_rules"]["discovery"] = {"complete": "true"}
        with self.assertRaisesRegex(MODULE.ReportError, "must be a boolean"):
            MODULE.normalize_audit_report(raw)


    def test_grouped_organization_only_audit_finalizes_without_an_ordinary_gap(self) -> None:
        raw = self.grouped_organization_report()
        raw["findings"] = []
        raw["signal_flow"] = {"component_flow_map": "HTTP request -> shared entry instrumentation"}
        report = MODULE.normalize_audit_report(raw)
        self.assertEqual(report["meta"]["status"], "Partial")
        self.assertEqual(len(report["findings"]), 1)
        self.assertEqual(report["findings"][0]["finding_group"], "organization-rules")
        rendered = MODULE.render_html(report, MODULE.empty_selection(report))
        self.assertIn("Organization gaps", rendered)


    def test_grouped_organization_unknown_coverage_has_no_selectable_gaps(self) -> None:
        raw = self.grouped_organization_report()
        org = raw["organization_rules"]
        org["findings"] = []
        org["auditFindings"] = []
        for row in org["coverage"]:
            row["status"] = "not_assessed"
        report = MODULE.normalize_audit_report(raw)
        self.assertEqual(report["organization_rules"]["default_selected_ids"], [])
        self.assertFalse(any(f.get("finding_group") == "organization-rules" for f in report["findings"]))
        self.assertEqual(len(report["organization_rules"]["coverage"]), 8)


    def test_organization_findings_use_bound_normal_selection_and_survive_normalization(self) -> None:
        report = MODULE.normalize_audit_report(self.organization_report())
        self.assertEqual(report, MODULE.normalize_audit_report(report))
        default = MODULE.load_selection(None, report)
        self.assertEqual(default["requested_ids"], ["ORG-rule-route"])
        selected = MODULE.normalize_selection({**MODULE.empty_selection(report), "requested_ids": ["ORG-rule-route"], "approved_ids": ["ORG-rule-route"]}, report)
        self.assertEqual(selected["approved_ids"], ["ORG-rule-route"])
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "otel-selection.json"
            explicit = MODULE.normalize_selection({**MODULE.empty_selection(report), "requested_ids": ["OTEL-001"], "approved_ids": ["OTEL-001"]}, report)
            path.write_text(json.dumps(explicit))
            self.assertEqual(MODULE.load_selection(path, report)["approved_ids"], ["OTEL-001"])
        changed = self.organization_report()
        changed["organization_rules"]["rulesHash"] = "rules-b"
        with self.assertRaises(MODULE.ReportError):
            MODULE.normalize_selection(selected, MODULE.normalize_audit_report(changed))


    def test_blocked_organization_requirement_stays_visible_and_unselectable(self) -> None:
        data = self.organization_report()
        data["organization_rules"]["auditFindings"][0]["selection_blocked_reason"] = "Route discovery is unfinished"
        report = MODULE.normalize_audit_report(data)
        self.assertEqual(MODULE.load_selection(None, report)["requested_ids"], [])
        with self.assertRaisesRegex(MODULE.ReportError, "Route discovery is unfinished"):
            MODULE.normalize_selection({**MODULE.empty_selection(report), "requested_ids": ["ORG-rule-route"]}, report)
        html = MODULE.render_html(report, MODULE.empty_selection(report))
        self.assertIn("Route discovery is unfinished", html)
        self.assertIn("Organization gaps", html)


    def test_legacy_organization_section_requests_refresh_without_breaking_other_findings(self) -> None:
        data = self.organization_report()
        del data["organization_rules"]["auditFindings"]
        report = MODULE.normalize_audit_report(data)
        self.assertTrue(report["organization_rules"]["needs_refresh"])
        self.assertEqual(len(report["findings"]), 2)
        self.assertEqual(MODULE.normalize_audit_report(report), report)


    def test_organization_browser_choices_persist_and_explicit_scope_wins(self) -> None:
        if shutil.which("node") is None:
            self.skipTest("Node.js is needed to execute the report's browser state")
        report = MODULE.normalize_audit_report(self.organization_report())
        html = MODULE.render_html(report, MODULE.load_selection(None, report), selection_is_explicit=False)
        restore = html[html.index("const organizationIds ="):html.index("const esc =")]
        apply = html[html.index("function applySelectionInput("):html.index("function setFindingOpen(")]
        script = r'''
const vm=require('node:vm'), fs=require('node:fs');
const p=JSON.parse(fs.readFileSync(0,'utf8')), storage=new Map();
function context(explicit=false, hash='rules-a', unavailable=false) {
 const requested=new Set(['ORG-rule-route']), selected=new Set(requested);
 const c={REPORT:{...p.report,organization_rules:{rulesHash:hash}},DATA:{service_root:'/application',selection_is_explicit:explicit},requested,selected,
 localStorage:{getItem:k=>{if(unavailable)throw Error('denied');return storage.get(k)||null},setItem:(k,v)=>{if(unavailable)throw Error('denied');storage.set(k,v)}},
 isSelectable:()=>true,findingLabel:id=>id,syncDependencyClosure:()=>{selected.clear();for(const id of requested)selected.add(id)},syncFindingSelectionState:()=>{},renderTray:()=>{},announceSelection:()=>{}};
 vm.createContext(c);vm.runInContext(p.restore+p.apply,c);return c;
}
const first=context();vm.runInContext("applySelectionInput({dataset:{id:'ORG-rule-route'},checked:false})",first);
const reload=context(), explicit=context(true), changed=context(false,'rules-b'), blocked=context(false,'rules-a',true);
process.stdout.write(JSON.stringify({deselected:!first.requested.has('ORG-rule-route'),reload:!reload.requested.has('ORG-rule-route'),explicit:explicit.requested.has('ORG-rule-route'),changed:changed.requested.has('ORG-rule-route'),blocked:blocked.requested.has('ORG-rule-route')}));
'''
        result = subprocess.run(["node", "-e", script], input=json.dumps({"report": report, "restore": restore, "apply": apply}), text=True, capture_output=True, check=True)
        self.assertTrue(all(json.loads(result.stdout).values()), result.stdout)


    def test_organization_labels_select_stable_ids_and_survive_report_reload(self) -> None:
        data = self.organization_report()
        first = data["organization_rules"]["auditFindings"][0]
        second = copy.deepcopy(first)
        second.update(id="ORG-other-route", priority="recommended", title="R1 · POST /checkout")
        data["organization_rules"]["auditFindings"].insert(0, second)
        data["organization_rules"]["findings"].append(
            {"id": second["id"], "selected": True, "status": "proposed"}
        )
        report = MODULE.normalize_audit_report(data)
        original = copy.deepcopy(report)
        selection = MODULE.load_selection(None, report)
        html = MODULE.render_html(report, selection, selection_is_explicit=False)
        initialization = html[html.index("const DATA ="):html.index("function selectedDecisionOption(")]
        presentation = html[html.index("function findingSelectionPresentation("):html.index("function findingPrimaryActionLabel(")]
        card = html[html.index("function renderFindingCard("):html.index("function renderCards(")]
        apply = html[html.index("function applySelectionInput("):html.index("function setFindingOpen(")]
        script = r'''
const vm=require('node:vm'), fs=require('node:fs');
const p=JSON.parse(fs.readFileSync(0,'utf8')), storage=new Map();
function open() {
 const c={localStorage:{getItem:k=>storage.get(k)||null,setItem:(k,v)=>storage.set(k,v)},
 lifecycleStatus:()=>"proposed",sourceHtml:String,telemetryShapeFor:()=>"1 span",
 findingPrimaryActionLabel:()=>"Change",decisionSelectionControl:()=>"",findingNextStep:()=>"Select",
 syncFindingSelectionState:()=>{},renderTray:()=>{},announceSelection:m=>c.announcement=m};
 vm.createContext(c);vm.runInContext(p.initialization+p.presentation+p.card+p.apply+`
 Object.assign(selectionEligibility, DATA.selection_eligibility);
 function syncDependencyClosure(){selected.clear();for(const id of requested)selected.add(id)}
 this.cards=()=>DISPLAY_FINDINGS.map(renderFindingCard);
 this.ids=()=>Array.from(requested);
 this.choose=input=>applySelectionInput(input);
 `,c);return c;
}
const first=open(), cards=first.cards(), target=cards.find(card=>card.includes('class="fid">org-2<'));
const stableId=target.match(/data-id="([^"]+)"/)[1];
first.choose({dataset:{id:stableId},checked:false});
const reload=open();
process.stdout.write(JSON.stringify({cards,stableId,selected:first.ids(),reopened:reload.ids(),
 announcement:first.announcement,choices:JSON.parse(Array.from(storage.values())[0])}));
'''
        result = subprocess.run(
            ["node", "-e", script],
            input=json.dumps({"initialization": initialization, "presentation": presentation, "card": card, "apply": apply}),
            text=True, capture_output=True, check=True,
        )
        actual = json.loads(result.stdout)
        self.assertEqual(actual["stableId"], "ORG-other-route")
        self.assertIn("ORG-rule-route", actual["selected"])
        self.assertNotIn("ORG-other-route", actual["selected"])
        self.assertEqual(actual["selected"], actual["reopened"])
        self.assertEqual(actual["announcement"], "org-2 deselected.")
        self.assertEqual(actual["choices"], {"ORG-other-route": False})
        org_cards = [card for card in actual["cards"] if 'class="fid">org-' in card]
        self.assertEqual(len(org_cards), 2)
        for index, card in enumerate(org_cards, 1):
            self.assertIn(f'aria-label="Select org-{index} for instrumentation"', card)
        self.assertTrue(any('class="fid">OTEL-001<' in card for card in actual["cards"]))
        saved = MODULE.normalize_selection(
            {**MODULE.empty_selection(report), "requested_ids": actual["selected"], "approved_ids": actual["selected"]}, report
        )
        self.assertEqual(saved["approved_ids"], ["ORG-rule-route"])
        self.assertEqual(report, original)


    def test_selected_organization_label_matches_instrumentation_and_verification(self) -> None:
        data = self.organization_report()
        second = copy.deepcopy(data["organization_rules"]["auditFindings"][0])
        second.update(id="ORG-second-route", organization_rule_id="R2", title="R2 · GET /checkout")
        data["organization_rules"]["auditFindings"].append(second)
        report = MODULE.normalize_audit_report(data)
        original = copy.deepcopy(report)
        digest = MODULE.audit_digest(report)
        selection = MODULE.normalize_selection(
            {**MODULE.empty_selection(report), "requested_ids": [second["id"]], "approved_ids": [second["id"]]}, report
        )
        raw_implementation = sample_instrumentation(report, digest, selection)
        raw_implementation = json.loads(json.dumps(raw_implementation).replace("OTEL-001", second["id"]))
        implementation = MODULE.normalize_instrumentation(raw_implementation, report, selection)
        raw_verify = sample_verify(report, digest, MODULE.instrumentation_digest(implementation))
        raw_verify = json.loads(json.dumps(raw_verify).replace("OTEL-001", second["id"]))
        verify = MODULE.normalize_verify(raw_verify, report, selection, implementation)
        labels = MODULE.finding_labels(report)
        self.assertEqual(labels[second["id"]], "org-2")
        for proof in (None, verify):
            rendered = MODULE.render_instrumentation_html(report, selection, implementation, proof)
            self.assertIn('<code>org-2</code>', rendered)
            self.assertNotIn('<code>org-1</code>', rendered)
            self.assertIn('id="selected-ORG-second-route"', rendered)
        self.assertIn('<code>org-1</code>', MODULE.render_unselected_findings(report, selection))
        self.assertEqual(report, original)
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "audit.json"
            path.write_text(json.dumps(data))
            result = subprocess.run([sys.executable, str(SCRIPT), "finding-labels", str(path)], text=True, capture_output=True, check=True)
            self.assertEqual(json.loads(result.stdout), labels)


    def test_instrumentation_completion_does_not_claim_verification_success(self) -> None:
        report = MODULE.normalize_audit_report(sample_report())
        digest = MODULE.audit_digest(report)
        selection = MODULE.normalize_selection(
            {**MODULE.empty_selection(report), "requested_ids": ["OTEL-001"], "approved_ids": ["OTEL-001"]}, report
        )
        raw = sample_instrumentation(report, digest, selection)
        raw["meta"]["result"] = "Pass"
        raw["findings"][0]["status"] = "working"
        implementation = MODULE.normalize_instrumentation(raw, report, selection)
        original = copy.deepcopy(implementation)
        pending = MODULE.render_instrumentation_html(report, selection, implementation)
        self.assertIn("Instrumentation changes recorded — verification result missing", pending)
        self.assertNotIn("Verification not run", pending)
        self.assertIn("0 of 1 selected telemetry requirement is verified.", pending)
        self.assertIn("1 telemetry change awaits verification.", pending)
        self.assertNotIn("Overall result:", pending)
        self.assertNotIn("0 of 1 telemetry change is proven", pending)
        self.assertNotIn("Instrumentation and verification complete", pending)
        proof = MODULE.normalize_verify(
            sample_verify(report, digest, MODULE.instrumentation_digest(implementation)), report, selection, implementation
        )
        for state, expected in [
            ("Not run", "Instrumentation changes recorded — verification not run"),
            ("Partial", "Verification incomplete — no observed failures"),
            ("Blocked", "Verification blocked"),
            ("Fail", "Verification failed — 1 observed failure"),
            ("Pass", "Instrumentation and verification complete"),
        ]:
            with self.subTest(verification=state):
                current = copy.deepcopy(proof)
                current["meta"]["result"] = state
                row = current["findings"][0]
                row["status"] = "not_working" if state == "Fail" else "working" if state == "Pass" else "not_proven"
                for item in row["item_results"]:
                    item["status"] = row["status"]
                text = MODULE.render_instrumentation_summary(selection, implementation, current)
                self.assertIn(expected, text)
                self.assertNotIn("Overall result:", text)
                if state != "Pass":
                    self.assertNotIn("Instrumentation and verification complete", text)
                if state == "Not run":
                    self.assertIn("1 telemetry change awaits verification.", text)
                    page = MODULE.render_instrumentation_html(report, selection, implementation, current)
                    self.assertIn("<span>Verification not run</span>", page)
                    self.assertNotIn("<span>Verification included</span>", page)
                elif state == "Pass":
                    self.assertIn("1 of 1 telemetry change is proven.", text)
        complete_proof = copy.deepcopy(proof)
        complete_proof["meta"]["result"] = "Pass"
        for row in complete_proof["findings"]:
            row["status"] = "working"
            for item in row["item_results"]:
                item["status"] = "working"
        for state, expected in [
            ("Partial", "Instrumentation incomplete"),
            ("Fail", "Instrumentation failed"),
            ("Blocked", "Instrumentation blocked"),
            ("Not run", "Instrumentation not run"),
        ]:
            with self.subTest(implementation=state, verification="Pass"):
                current = copy.deepcopy(implementation)
                current["meta"]["result"] = state
                text = MODULE.render_instrumentation_summary(selection, current, complete_proof)
                self.assertIn(expected + " — verification complete", text)
                self.assertNotIn("Instrumentation and verification complete", text)
        self.assertEqual(implementation, original)
        self.assertEqual(implementation["meta"]["result"], "Pass")


    def test_pending_proof_wording_handles_plural_and_proof_only_scope(self) -> None:
        implementation = {"meta": {"result": "Pass"}, "findings": [{"status": "working", "telemetry_changes": [{}, {}]}]}
        pending = MODULE.render_instrumentation_summary({}, implementation, None)
        self.assertIn("2 telemetry changes await verification.", pending)
        self.assertNotIn("Overall result:", pending)
        implementation["findings"][0]["telemetry_changes"] = []
        proof_only = MODULE.render_instrumentation_summary({}, implementation, None)
        self.assertIn("No telemetry changes were recorded; this is proof-only scope.", proof_only)
        self.assertNotIn("Overall result:", proof_only)


    def test_workflow_result_requires_both_completed_stages(self) -> None:
        for implementation_result in MODULE.RESULT_STATUSES:
            for verification_result in [None, *MODULE.RESULT_STATUSES]:
                with self.subTest(implementation=implementation_result, verification=verification_result):
                    implementation = {"meta": {"result": implementation_result}, "findings": []}
                    verification = {"meta": {"result": verification_result}} if verification_result else None
                    result = MODULE.aggregate_instrumentation_result(implementation, verification)
                    self.assertEqual(result == "Pass", implementation_result == verification_result == "Pass")
                    if "Fail" in (implementation_result, verification_result):
                        self.assertEqual(result, "Fail")


    def test_selected_scope_counts_unfinished_requirements_and_separates_written_reviews(self) -> None:
        implementation = {
            "meta": {"result": "Partial"},
            "findings": [
                {"id": "A", "status": "working", "telemetry_changes": [{}]},
                {"id": "B", "status": "not_proven", "telemetry_changes": []},
            ],
        }
        verified = {
            "meta": {"result": "Partial"},
            "findings": [
                {"id": "A", "status": "working", "scenarios": [], "item_results": [
                    {"status": "working", "proof_mode": "unit", "visibility": "not_explorer_visible"},
                ]},
                {"id": "B", "status": "not_proven", "scenarios": [], "item_results": []},
            ],
        }
        summary = MODULE.render_instrumentation_summary({"approved_ids": ["A", "B"]}, implementation, verified)
        self.assertIn("1 of 2 selected telemetry requirements are verified.", summary)
        self.assertIn("1 of 1 telemetry change is proven.", summary)
        self.assertNotIn("Instrumentation and verification complete", summary)
        implementation["findings"].pop()
        verified["findings"].pop()
        implementation["meta"]["result"] = verified["meta"]["result"] = "Pass"
        excluded = MODULE.render_instrumentation_summary({"approved_ids": ["A"]}, implementation, verified)
        self.assertIn("1 of 1 selected telemetry requirement is verified.", excluded)
        self.assertNotIn("1 of 2", excluded)

        implementation["findings"].append({"id": "ORG-G-R1", "status": "working", "telemetry_changes": []})
        verified["findings"].append({"id": "ORG-G-R1", "status": "working", "scenarios": [], "item_results": []})
        report = {"findings": [{"id": "ORG-G-R1", "finding_group": "organization-rules"}]}
        written = MODULE.render_instrumentation_summary({"approved_ids": ["A", "ORG-G-R1"]}, implementation, verified, report)
        self.assertIn("1 of 1 selected telemetry requirement is verified.", written)
        self.assertIn("1 selected written requirement uses source review", written)
        self.assertNotIn("2 of 2 selected telemetry", written)


    def test_grouped_written_requirements_are_not_counted_as_telemetry_proof(self) -> None:
        for variant in ("written", "typed", "typed-legacy-id", "mixed", "telemetry-change"):
            with self.subTest(variant=variant):
                finding = {"id": "ORG-grouped", "finding_group": "organization-rules", "organization_rule_ids": ["R1"]}
                definitions = [{"id": "R1", "definition": {"id": "R1", "text": "Redact credentials"}}]
                if variant == "typed-legacy-id":
                    finding["id"] = "ORG-G-R1"
                if variant in {"typed", "typed-legacy-id"}:
                    definitions[0]["definition"] = {"id": "R1", "check": {"type": "span.required"}}
                if variant == "mixed":
                    finding["organization_rule_ids"].append("R2")
                    definitions.append({"id": "R2", "definition": {"id": "R2", "check": {"type": "span.required"}}})
                changes = [{}] if variant == "telemetry-change" else []
                report = {"findings": [finding], "organization_rules": {"ruleDefinitions": definitions}}
                instrumentation = {"meta": {"result": "Pass"}, "findings": [{"id": finding["id"], "status": "working", "telemetry_changes": changes}]}
                verification = {"meta": {"result": "Pass"}, "findings": [{"id": finding["id"], "status": "working", "scenarios": [], "item_results": []}]}
                for selection in ({}, {"approved_ids": [finding["id"]]}):
                    summary = MODULE.render_instrumentation_summary(selection, instrumentation, verification, report)
                    if variant == "written":
                        self.assertIn("No telemetry requirements were selected.", summary)
                        self.assertIn("1 selected written requirement uses source review", summary)
                        self.assertNotIn("telemetry requirement is verified", summary)
                    else:
                        self.assertIn("1 of 1 selected telemetry requirement is verified.", summary)
                        self.assertNotIn("selected written requirement", summary)



    def test_validate_flow_distinguishes_valid_reports_from_completed_work_and_rejects_stale_proof(self) -> None:
        fixtures = Path(__file__).parents[3] / "evals/go/chi-basic/eval/inputs"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in ["otel-audit.json", "otel-selection.json", "otel-instrumentation.json", "otel-verify.json"]:
                shutil.copy2(fixtures / name, root / name)
            command = [sys.executable, str(SCRIPT), "validate-flow", str(root / "otel-audit.json"),
                       "--selection-json", str(root / "otel-selection.json"),
                       "--instrumentation-json", str(root / "otel-instrumentation.json")]
            pending = subprocess.run(command, text=True, capture_output=True)
            self.assertEqual(pending.returncode, 0, pending.stderr)
            self.assertIn("report structure and bindings valid", pending.stdout)
            self.assertIn("verification: Missing; workflow complete: no", pending.stdout)
            command += ["--verify-json", str(root / "otel-verify.json")]
            completed = subprocess.run(command, text=True, capture_output=True)
            self.assertEqual(completed.returncode, 0, completed.stderr)
            self.assertIn("verification: Pass; workflow complete: yes", completed.stdout)
            stale = json.loads((root / "otel-verify.json").read_text())
            stale["instrumentation_sha256"] = "sha256:" + "0" * 64
            (root / "otel-verify.json").write_text(json.dumps(stale))
            rejected = subprocess.run(command, text=True, capture_output=True)
            self.assertNotEqual(rejected.returncode, 0)
            self.assertIn("verify.instrumentation_sha256 does not match instrumentation", rejected.stderr)
            self.assertNotIn("workflow complete: yes", rejected.stdout)


    def test_finalize_audit_preserves_saved_selection_over_organization_defaults(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            audit = root / "otel-audit.json"
            output = root / "otel.html"
            raw = self.grouped_organization_report()
            report = MODULE.normalize_audit_report(raw)
            raw["review_selection"] = {
                "schema_version": 1, "kind": "otel-selection",
                "audit_id": report["meta"]["audit_id"],
                "audit_sha256": MODULE.audit_digest(report),
                "requested_ids": ["OTEL-001"], "approved_ids": ["OTEL-001"],
            }
            audit.write_text(json.dumps(raw))
            before = audit.read_bytes()
            args = MODULE.build_parser().parse_args([
                "finalize-audit", str(audit), "--html", str(output), "--repo-root", str(root),
            ])
            with (
                mock.patch.object(MODULE, "start_or_reuse_report_server", return_value={"url": "http://127.0.0.1:1234/otel.html"}),
                mock.patch("builtins.print"),
            ):
                self.assertEqual(MODULE.cmd_finalize_audit(args), 0)
            html = output.read_text()
            self.assertIn('"requested_ids":["OTEL-001"]', html)
            self.assertIn('"approved_ids":["OTEL-001"]', html)
            self.assertEqual(audit.read_bytes(), before)


    def test_finalization_preserves_organization_only_results_until_complete_verification(self) -> None:
        for section in ("organization_rules", "organization_guidance"):
            with self.subTest(section=section), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                verification = root / "otel-verify.json"
                text = json.dumps({section: {"status": "agent_reviewed"}})
                verification.write_text(text)
                output = root / "otel-instrumentation.html"
                output.write_text("previous complete report")
                args = MODULE.build_parser().parse_args([
                    "finalize-instrumentation", str(root / "otel-audit.json"), "-o", str(output),
                    "--selection-json", str(root / "otel-selection.json"),
                    "--instrumentation-json", str(root / "otel-instrumentation.json"),
                    "--verify-json", str(verification),
                ])
                with mock.patch.object(MODULE, "start_or_reuse_report_server") as server:
                    with self.assertRaisesRegex(MODULE.ReportError, "contains only organization results.*otel-verify"):
                        MODULE.cmd_finalize_instrumentation(args)
                    server.assert_not_called()
                self.assertEqual(verification.read_text(), text)
                self.assertEqual(output.read_text(), "previous complete report")


    def test_finalization_requires_current_verification_before_replacing_html(self) -> None:
        fixtures = Path(__file__).parents[3] / "evals/go/chi-basic/eval/inputs"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in ["otel-audit.json", "otel-selection.json", "otel-instrumentation.json"]:
                shutil.copy2(fixtures / name, root / name)
            output = root / "otel-instrumentation.html"
            output.write_text("previous complete report")
            args = MODULE.build_parser().parse_args([
                "finalize-instrumentation", str(root / "otel-audit.json"), "-o", str(output),
                "--selection-json", str(root / "otel-selection.json"),
                "--instrumentation-json", str(root / "otel-instrumentation.json"),
                "--verify-json", str(root / "otel-verify.json"), "--repo-root", str(root),
            ])
            with mock.patch.object(MODULE, "start_or_reuse_report_server") as server:
                with self.assertRaisesRegex(MODULE.ReportError, "continue this instrumentation run"):
                    MODULE.cmd_finalize_instrumentation(args)
                self.assertEqual(output.read_text(), "previous complete report")
                server.assert_not_called()
                stale = json.loads((fixtures / "otel-verify.json").read_text())
                stale["instrumentation_sha256"] = "sha256:" + "0" * 64
                (root / "otel-verify.json").write_text(json.dumps(stale))
                with self.assertRaisesRegex(MODULE.ReportError, "does not match instrumentation"):
                    MODULE.cmd_finalize_instrumentation(args)
                self.assertEqual(output.read_text(), "previous complete report")
                server.assert_not_called()
            shutil.copy2(fixtures / "otel-verify.json", root / "otel-verify.json")
            with (
                mock.patch.object(MODULE, "start_or_reuse_report_server", return_value={"url": "http://127.0.0.1:1234/otel-instrumentation.html"}),
                mock.patch.object(MODULE, "report_server_url", return_value="http://127.0.0.1:1234/otel.html"),
                mock.patch("builtins.print") as printed,
            ):
                self.assertEqual(MODULE.cmd_finalize_instrumentation(args), 0)
            result = json.loads(printed.call_args.args[0])
            self.assertEqual(result["operation"], "finalize-instrumentation")
            self.assertTrue(result["complete"])
            self.assertIn("Instrumentation and verification complete", output.read_text())
            blocked = json.loads((fixtures / "otel-verify.json").read_text())
            blocked["meta"]["result"] = "Blocked"
            for finding in blocked["findings"]:
                finding.update(status="not_proven", remaining=["The required runtime is unavailable."])
                for scenario in finding["scenarios"]:
                    scenario.update(status="blocked", proof_mode="not_run", visibility="not_proven",
                                    commands=["go version"], evidence=[".observe/evidence/runtime-probe.txt"],
                                    observed_telemetry=[], product_validation=[], trace_ids=[],
                                    blocking_reason="The required runtime is unavailable.",
                                    unobserved_outcome="Application telemetry could not be observed.")
            (root / "otel-verify.json").write_text(json.dumps(blocked))
            with (
                mock.patch.object(MODULE, "start_or_reuse_report_server", return_value={"url": "http://127.0.0.1:1234/otel-instrumentation.html"}),
                mock.patch.object(MODULE, "report_server_url", return_value="http://127.0.0.1:1234/otel.html"),
                mock.patch("builtins.print") as printed,
            ):
                self.assertEqual(MODULE.cmd_finalize_instrumentation(args), 0)
            self.assertFalse(json.loads(printed.call_args.args[0])["complete"])
            self.assertIn("Verification blocked", output.read_text())
            self.assertNotIn("Instrumentation and verification complete", output.read_text())
