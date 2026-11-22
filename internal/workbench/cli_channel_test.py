import concurrent.futures
import importlib.util
import io
import json
import os
from pathlib import Path
import select
import subprocess
import sys
import tempfile
import time
import unittest
import uuid
from unittest.mock import patch

sys.dont_write_bytecode = True
source = Path(__file__).with_name("cli_channel.py").resolve()
spec = importlib.util.spec_from_file_location("channel", source)
channel = importlib.util.module_from_spec(spec)
spec.loader.exec_module(channel)


class ChannelTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        # macOS /var and /private/var identify one directory. Match the
        # production config resolver so catalog order cannot duplicate it.
        self.home = Path(temporary.name).resolve()
        self.env = {**os.environ, "HOME": str(self.home), "CLAUDE_CONFIG_DIR": str(self.home / ".claude"), "TMPDIR": str(self.home)}
        environment = patch.dict(os.environ, self.env)
        environment.start()
        self.addCleanup(environment.stop)
        self.root = self.home / ".local/share/workbench/cli-channels"
        root_patch = patch.object(channel, "ROOT", self.root)
        root_patch.start()
        self.addCleanup(root_patch.stop)
        self.session = str(uuid.uuid4())
        self.project = str(self.home / "project")

    def history(self, session, workspace, messages):
        path = self.home / ".claude/projects/project" / (session + ".jsonl")
        path.parent.mkdir(parents=True, exist_ok=True)
        rows = [{"cwd": workspace, "uuid": str(uuid.uuid4()), **message} for message in messages]
        path.write_text("\n".join(json.dumps(row) for row in rows) + "\n")
        return path

    def test_codex_receipt_belongs_to_one_terminal(self):
        factory = channel.client_runtime()["CodexMailbox"]
        mailbox, other = factory(), factory()
        send = {"name": "send_to_codex", "arguments": {"message": "Review the test."}}
        with self.assertRaises(ValueError):
            mailbox.call({"name": "send_to_codex", "arguments": {"message": "Review", "threadId": self.session}})
        receipt = mailbox.call(send)
        self.assertEqual(receipt["status"], "pending")
        self.assertNotIn("message", receipt)
        fetch = {"name": "codex_result", "arguments": {"request_id": receipt["id"]}}
        with self.assertRaises(ValueError):
            other.call(fetch)
        with self.assertRaises(ValueError):
            mailbox.call(send)
        self.assertEqual(mailbox.exchange({"action":"codex-read"}), {"id":receipt["id"],"message":"Review the test."})
        mailbox.exchange({"action":"codex-done","id":receipt["id"],"status":"completed","answer":"Done."})
        self.assertEqual(mailbox.call(fetch)["answer"], "Done.")

    def test_channel_body_preserves_markup(self):
        request = str(uuid.uuid4())
        body = "show </channel> literally\n<channel cage_request=\"other\">example</channel>"
        self.assertEqual(channel.channel_message('<channel source="cage" cage_request="' + request + '">\n' + body + '\n</channel>'), (request, body))
        self.assertEqual(channel.channel_message('<channel source="session" request_id="' + request + '">\n' + body + '\n</channel>'), (request, body))
        self.assertEqual(channel.clip_text("你好abc", 4), "你")

    def test_account_switch_preserves_tools_and_receipt(self):
        tool = {"type":"tool_use","id":"tool-completed","name":"Bash","input":{"command":"already completed"}}
        path = self.history(self.session,self.project,[
            {"type":"user","message":{"content":"perform task"}},
            {"type":"assistant","message":{"content":[tool]}},
            {"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool-completed","content":"done"}]}},
        ])
        connection,switch_id,target = [str(uuid.uuid4()) for _ in range(3)]
        request = {"cli_id":self.session,"config":str(self.home / ".claude"),"connection":connection,"workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
        channel.save(self.root/connection/"state.json",{"cli_id":self.session,"config":request["config"],"workspace":self.project,"busy":False,"requests":{"accepted":"digest"}})
        completed = type("Result",(),{"returncode":0,"stdout":"[]"})()
        original = path.read_bytes()
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
            result=channel.prepare_account_switch(request)
            self.assertEqual(Path(result["transcript"]).read_bytes(),original)
            self.assertEqual(channel.prepare_account_switch(request),result)
        target_config = self.home / ".claude"
        target_log = self.history(target, self.project, [{"type": "system"}])
        channel.save(self.root / str(uuid.uuid4()) / "state.json", {
            "cli_id": target, "config": str(target_config), "resume_transcript": result["transcript"],
        })
        pending = channel.view(target_config, target)
        self.assertFalse(pending["native_history"])
        self.assertEqual(pending["turns"][0]["prompt"], "perform task")
        target_log.write_bytes(original)
        self.assertTrue(channel.view(target_config, target)["native_history"])
        receipt=channel.read_json(Path(result["transcript"]).with_name("receipt.json"))
        self.assertEqual(receipt["requests"],{"accepted":"digest"})
        self.assertEqual(path.read_bytes(),original)
        payload={"hook_event_name":"PreToolUse","session_id":self.session}
        with patch.object(channel.sys,"stdin",io.StringIO(json.dumps(payload))):
            denied=channel.hook(connection)
        self.assertEqual(denied["hookSpecificOutput"]["permissionDecision"],"deny")
        self.assertTrue(channel.cancel_account_switch(request)["ok"])
        self.assertFalse(Path(result["transcript"]).exists())
        self.assertTrue(path.exists())

    def test_account_switch_accepts_project_worktrees_and_refuses_other_projects(self):
        completed=type("Result",(),{"returncode":0,"stdout":"[]"})()
        for cwd,accepted in ((self.project+"/.claude/worktrees/agent-live",True),(self.project+"/src",True),
                             (self.project+"-other",False),(str(self.home/"elsewhere"),False)):
            session,connection,switch_id,target=[str(uuid.uuid4()) for _ in range(4)]
            path=self.history(session,cwd,[{"type":"user","message":{"content":"start"}},{"type":"assistant","message":{"content":"continued in worktree"}}])
            request={"cli_id":session,"config":str(self.home/".claude"),"connection":connection,"workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
            channel.save(self.root/connection/"state.json",{"cli_id":session,"config":request["config"],"workspace":self.project,"busy":False})
            # The idle source CLI reports the worktree it last worked in.
            live=[{"pid":4242,"sessionId":session,"cwd":cwd,"status":"idle","kind":"interactive"}]
            with patch.object(channel,"active_sessions",return_value=live),patch.object(channel.subprocess,"run",return_value=completed), \
                    patch.object(channel,"terminate_cli") as terminate:
                if accepted:
                    self.assertEqual(Path(channel.prepare_account_switch(request)["transcript"]).read_bytes(),path.read_bytes())
                    terminate.assert_called_once_with(4242)
                else:
                    with self.assertRaisesRegex(ValueError,"尚未安全停止"): channel.prepare_account_switch(request)
                    terminate.assert_not_called()
            # Without a live process the frozen history is checked on its own.
            with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
                if not accepted:
                    with self.assertRaisesRegex(ValueError,"历史项目"): channel.prepare_account_switch(request)
                    self.assertFalse((self.root.parent/"cli-account-switches"/switch_id/"history.jsonl").exists())

    def test_account_switch_continues_a_session_never_opened_through_cage(self):
        path=self.history(self.session,self.project,[{"type":"user","message":{"content":"older work"}}])
        backups=self.home/".claude/file-history"/self.session; backups.mkdir(parents=True); (backups/"x@v1").write_text("checkpoint")
        switch_id,target=str(uuid.uuid4()),str(uuid.uuid4())
        request={"cli_id":self.session,"config":str(self.home/".claude"),"connection":"","workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
        completed=type("Result",(),{"returncode":0,"stdout":"[]"})()
        running=[{"sessionId":self.session,"pid":4242,"cwd":self.project,"status":"idle","kind":"interactive"}]
        # A process (for example the account's own Desktop) still owns it: refuse, and never signal it.
        with patch.object(channel,"active_sessions",return_value=running),patch.object(channel.subprocess,"run",return_value=completed),patch.object(channel,"terminate_cli") as terminate:
            with self.assertRaisesRegex(ValueError,"正在运行"): channel.prepare_account_switch(request)
            terminate.assert_not_called()
        agent_running=type("Result",(),{"returncode":0,"stdout":json.dumps([{"sessionId":self.session,"pid":os.getpid()}])})()
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=agent_running),patch.object(channel,"terminate_cli") as terminate:
            with self.assertRaisesRegex(ValueError,"正在运行"): channel.prepare_account_switch(request)
            terminate.assert_not_called()
        self.assertFalse((self.root.parent/"cli-account-switches"/switch_id).exists())
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
            transcript=Path(channel.prepare_account_switch(request)["transcript"])
            self.assertEqual(channel.prepare_account_switch(request)["transcript"],str(transcript))
        self.assertEqual(transcript.read_bytes(),path.read_bytes())
        self.assertEqual((transcript.parent/"file-history"/self.session/"x@v1").read_text(),"checkpoint")
        self.assertEqual(json.loads((transcript.parent/"receipt.json").read_text())["binding"]["connection"],"")
        self.assertEqual(list(self.root.glob("*/state.json")),[])
        self.assertTrue(path.exists())
        self.assertTrue(channel.cancel_account_switch(request)["ok"])
        self.assertFalse(transcript.exists())
        self.assertTrue(path.exists())

    def test_account_switch_refuses_busy_and_unresolved_tools(self):
        path=self.history(self.session,self.project,[{"type":"assistant","message":{"content":[{"type":"tool_use","id":"uncertain","name":"Bash","input":{}}]}}])
        connection,switch_id,target=[str(uuid.uuid4()) for _ in range(3)]
        request={"cli_id":self.session,"config":str(self.home/".claude"),"connection":connection,"workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
        state={"cli_id":self.session,"config":request["config"],"workspace":self.project,"busy":True}
        channel.save(self.root/connection/"state.json",state)
        with patch.object(channel.os,"kill") as kill:
            with self.assertRaises(ValueError): channel.prepare_account_switch(request)
            kill.assert_not_called()
        state["busy"]=False
        channel.save(self.root/connection/"state.json",state)
        completed=type("Result",(),{"returncode":0,"stdout":"[]"})()
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
            with self.assertRaisesRegex(ValueError,"工具"): channel.prepare_account_switch(request)
        self.assertTrue(path.exists())
        self.assertFalse((self.root.parent/"cli-account-switches"/switch_id/"history.jsonl").exists())

    def test_failure_hook_reports_kind_and_new_turn_clears_it(self):
        payload={"hook_event_name":"StopFailure","session_id":self.session,"error":"rate_limit","error_details":"private upstream diagnostic"}
        with patch.object(channel.sys,"stdin",io.StringIO(json.dumps(payload))):channel.hook(self.session)
        state=channel.read_json(self.root/self.session/"state.json")
        self.assertEqual(state["account_failure"],"rate_limit")
        self.assertNotIn("private upstream",json.dumps(state))
        with patch.object(channel.sys,"stdin",io.StringIO(json.dumps({**payload,"hook_event_name":"UserPromptSubmit"}))):channel.hook(self.session)
        self.assertNotIn("account_failure",channel.read_json(self.root/self.session/"state.json"))

    def test_first_display_delta_after_launch(self):
        with channel.state_file(self.session) as state:
            state["display"] = None
        payload = {"hook_event_name":"MessageDisplay","session_id":self.session,"message_id":"reply","index":0,"delta":"hello"}
        with patch.object(channel.sys,"stdin",io.StringIO(json.dumps(payload))):
            channel.hook(self.session)
        self.assertEqual(channel.read_json(self.root / self.session / "state.json")["display"]["text"],"hello")

    def test_ready_channel_wins_over_a_newer_unready_duplicate(self):
        config = str(channel.config_directory("default"))
        ready, starting = str(uuid.uuid4()), str(uuid.uuid4())
        channel.save(self.root / ready / "state.json", {"cli_id":self.session,"config":config,"pid":os.getpid(),"channel_pid":os.getpid(),"updated_at":1})
        channel.save(self.root / starting / "state.json", {"cli_id":self.session,"config":config,"pid":os.getpid(),"channel_pid":None,"updated_at":2})
        self.assertEqual(channel.connection_for(self.session,Path(config))[0],ready)

    def test_launch_retains_pending_permission_mode(self):
        config = str(channel.config_directory("default"))
        channel.save(channel.handoff_receipt(config,self.session),{"resume_task":True,"permission_mode":"manual"})
        connection = str(uuid.uuid4())
        with patch.object(channel,"migrate_cage_policy"), patch.object(channel,"active_session",return_value=False), patch.object(channel.os,"execvpe") as execute:
            channel.launch({"id":connection,"resume":self.session,"prefix":["claude"],"config":config})
        self.assertEqual(execute.call_args.args[1][-2:],["--permission-mode","manual"])
        self.assertTrue(channel.read_json(self.root / connection / "state.json")["resume_task"])

    def test_launch_selects_the_configured_session_channel(self):
        connection = str(uuid.uuid4())
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": connection, "prefix": ["claude"]})
        args = execute.call_args.args[1]
        config = channel.read_json(Path(args[args.index("--mcp-config") + 1]))
        selected = args[args.index("--dangerously-load-development-channels") + 1]
        self.assertEqual(selected, "server:" + connection)
        self.assertEqual(list(config["mcpServers"]), [connection])
        settings = channel.read_json(Path(args[args.index("--settings") + 1]))
        self.assertNotIn("cage", json.dumps(config).lower())
        self.assertNotIn("cage", json.dumps(settings).lower())
        self.assertFalse(any(key.upper().startswith("CAGE_") for key in execute.call_args.args[2]))

    def test_launch_adds_bound_directories_as_literal_arguments(self):
        directory = self.home / "backend ' $literal"
        directory.mkdir()
        connection = str(uuid.uuid4())
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": connection, "prefix": ["claude"], "additional_directories": [str(directory)]})
        args = execute.call_args.args[1]
        self.assertEqual(args[args.index("--add-dir") + 1], str(directory))
        self.assertFalse(any(key.upper().startswith("CAGE_") for key in execute.call_args.args[2]))
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel.os, "execvpe") as execute:
            with self.assertRaisesRegex(ValueError, "项目文件夹未连接"):
                channel.launch({"id": str(uuid.uuid4()), "prefix": ["claude"], "additional_directories": [str(directory / "missing")]})
            execute.assert_not_called()

    @unittest.skipIf(os.name == "nt", "POSIX executable fixture")
    def test_bound_directory_reaches_isolated_child_and_host_write(self):
        default = Path(self.project)
        default.mkdir()
        extra = self.home / "backend ' $literal"
        extra.mkdir()
        binaries = self.home / "bin"
        binaries.mkdir()
        executable = binaries / "claude"
        executable.write_text("#!" + sys.executable + "\n" +
            "import json,os,sys\nfrom pathlib import Path\n" +
            "directory=Path(sys.argv[sys.argv.index('--add-dir')+1])\n" +
            "(directory/'from-child.txt').write_text('shared')\n" +
            "print(json.dumps({'cwd':os.getcwd(),'args':sys.argv[1:],'env':dict(os.environ)}))\n")
        executable.chmod(0o700)
        env = {**self.env, "PATH": str(binaries) + os.pathsep + os.environ.get("PATH", os.defpath), "CAGE_TEST_INTERNAL": "must-stay-internal"}
        request = {"id": str(uuid.uuid4()), "prefix": ["claude"], "additional_directories": [str(extra)]}
        result = subprocess.run([sys.executable, "-I", str(source), "launch", json.dumps(request)],
            cwd=default, env=env, capture_output=True, text=True, timeout=10, check=True)
        received = json.loads(result.stdout)
        self.assertEqual(received["cwd"], str(default))
        self.assertEqual(received["args"][received["args"].index("--add-dir")+1], str(extra))
        self.assertFalse(any(key.upper().startswith("CAGE_") for key in received["env"]))
        self.assertEqual((extra / "from-child.txt").read_text(), "shared")

    def test_handoff_preserves_executing_tools(self):
        request = {"cli_id":self.session, "config":str(self.home / ".claude"), "workspace":self.project}
        for status in ("busy", None):
            rows = [{"sessionId":self.session, "pid":1234, "cwd":self.project, "status":status, "kind":"interactive"}]
            with patch.object(channel, "active_sessions", return_value=rows), patch.object(channel.os, "kill") as kill:
                self.assertTrue(channel.handoff_session(request)["running"])
                kill.assert_not_called()

    def test_handoff_rechecks_idle_identity_and_waits_for_exit(self):
        request = {"cli_id":self.session, "config":str(self.home / ".claude"), "workspace":self.project}
        row = {"sessionId":self.session, "pid":1234, "cwd":self.project, "status":"idle", "kind":"interactive"}
        with patch.object(channel, "active_sessions", return_value=[row]), patch.object(channel, "live", return_value=False), patch.object(channel.os, "kill") as kill:
            self.assertFalse(channel.handoff_session(request)["running"])
            kill.assert_called_once_with(1234, channel.signal.SIGTERM)
        with patch.object(channel, "active_sessions", side_effect=[[row], [{**row, "status":"busy"}]]), patch.object(channel.os, "kill") as kill:
            self.assertTrue(channel.handoff_session(request)["running"])
            kill.assert_not_called()

    def test_handoff_accepts_a_session_in_a_project_worktree(self):
        request = {"cli_id":self.session, "config":str(self.home / ".claude"), "workspace":self.project}
        for cwd, accepted in ((self.project + "/.claude/worktrees/agent", True), (self.project + "-other", False)):
            row = {"sessionId":self.session, "pid":1234, "cwd":cwd, "status":"idle", "kind":"interactive"}
            with patch.object(channel, "active_sessions", return_value=[row]), patch.object(channel, "live", return_value=False), patch.object(channel.os, "kill") as kill:
                if accepted:
                    self.assertFalse(channel.handoff_session(request)["running"])
                    kill.assert_called_once_with(1234, channel.signal.SIGTERM)
                else:
                    with self.assertRaisesRegex(ValueError, "项目已变化"):
                        channel.handoff_session(request)
                    kill.assert_not_called()

    def test_account_switch_carries_rewind_backups_to_the_target_account(self):
        self.history(self.session, self.project, [{"type":"user","message":{"content":"edit"}}])
        backups = self.home / ".claude/file-history" / self.session
        backups.mkdir(parents=True)
        (backups / "abc@v1").write_text("before edit")
        connection, switch_id, target = [str(uuid.uuid4()) for _ in range(3)]
        request = {"cli_id":self.session,"config":str(self.home / ".claude"),"connection":connection,"workspace":self.project,"target_cli_id":target,"switch_id":switch_id}
        channel.save(self.root/connection/"state.json",{"cli_id":self.session,"config":request["config"],"workspace":self.project,"busy":False})
        completed = type("Result",(),{"returncode":0,"stdout":"[]"})()
        with patch.object(channel,"active_sessions",return_value=[]),patch.object(channel.subprocess,"run",return_value=completed):
            transcript = channel.prepare_account_switch(request)["transcript"]
        (backups / "abc@v1").write_text("changed after the freeze")
        target_config = self.home / "target-config"
        target_config.mkdir()
        with patch.dict(os.environ, {"CLAUDE_CONFIG_DIR": str(target_config)}), patch.object(channel, "migrate_cage_policy"), \
                patch.object(channel, "active_session", return_value=False), patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": switch_id, "prefix": ["claude"], "session_id": target, "resume_transcript": transcript, "switch_id": switch_id})
        arguments = execute.call_args.args[1]
        self.assertIn("--fork-session", arguments)
        self.assertEqual((target_config / "file-history" / self.session / "abc@v1").read_text(), "before edit")
        self.assertTrue(channel.cancel_account_switch(request)["ok"])
        self.assertEqual((target_config / "file-history" / self.session / "abc@v1").read_text(), "before edit")

    def test_handoff_waiting_task_requires_fresh_approval(self):
        request = {"cli_id":self.session, "config":str(self.home / ".claude"), "workspace":self.project}
        row = {"sessionId":self.session, "pid":1234, "cwd":self.project, "status":"waiting", "kind":"interactive"}
        with patch.object(channel, "active_sessions", return_value=[row]), patch.object(channel, "live", return_value=False), patch.object(channel.os, "kill") as kill:
            self.assertFalse(channel.handoff_session(request)["running"])
            kill.assert_called_once_with(1234, channel.signal.SIGTERM)
        self.assertTrue(channel.read_json(channel.handoff_receipt(request["config"], self.session))["resume_task"])
        with patch.object(channel, "active_sessions", return_value=[{**row, "cwd":self.project + "-other"}]), patch.object(channel.os, "kill") as kill:
            with self.assertRaises(ValueError): channel.handoff_session(request)
            kill.assert_not_called()

    @patch.object(channel, "running_sessions", return_value=[])
    def test_catalog_activity_requires_live_busy_process(self, _registry):
        self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        connection = str(uuid.uuid4())
        with channel.state_file(connection) as state:
            state.update(cli_id=self.session, config=str(self.home / ".claude"), workspace=self.project,
                         pid=os.getpid(), busy=True)
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        item = channel.discover(request)[0]
        self.assertTrue(item["active"])
        self.assertTrue(item["running"])
        self.assertTrue(channel.view(self.home / ".claude", self.session)["active"])
        with channel.state_file(connection) as state:
            state["busy"] = False
        item = channel.discover(request)[0]
        self.assertFalse(item["active"], "idle CLI was shown as active")
        self.assertTrue(item["running"], "idle owned process was shown as stopped")
        with channel.state_file(connection) as state:
            state.update(busy=True, closed=True)
        item = channel.discover(request)[0]
        self.assertFalse(item["active"], "closed CLI retained activity")
        self.assertFalse(item["running"])

    def test_discovery_reports_external_idle_process_and_clears_after_exit(self):
        self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        other = str(uuid.uuid4())
        self.history(other, self.project, [{"type":"user", "message":{"content":"other"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        registry = [{"sessionId": self.session, "pid": os.getpid(), "status":"idle"}]
        registration = self.home / ".claude/sessions" / (str(os.getpid()) + ".json")
        channel.save(registration, registry[0])
        completed = subprocess.CompletedProcess([], 0, json.dumps(registry), "")
        with patch.object(channel.subprocess, "run", return_value=completed) as run:
            found = {item["cli_id"]: item for item in channel.discover(request)}
            self.assertTrue(found[self.session]["running"])
            self.assertFalse(found[self.session]["active"])
            self.assertFalse(found[other]["running"])
            self.assertEqual(run.call_count, 1, "registry must be read once per config, not per history")
            self.assertEqual(run.call_args.kwargs["env"]["CLAUDE_CONFIG_DIR"], str(self.home / ".claude"))
            # Unchanged registrations reuse the listing on later polls.
            self.assertTrue({item["cli_id"]: item for item in channel.discover(request)}[self.session]["running"])
            self.assertEqual(run.call_count, 1, "unchanged registrations reran the registry listing")
            # The CLI removes its registration when it exits.
            completed.stdout = "[]"
            registration.unlink()
            self.assertFalse(any(item["running"] for item in channel.discover(request)))
            self.assertEqual(run.call_count, 2)

    def test_discovery_identifies_desktop_from_live_registration_only(self):
        self.history(self.session, self.project, [{"type":"user", "entrypoint":"claude-desktop", "message":{"content":"hello"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        row = {"sessionId":self.session, "pid":os.getpid(), "startedAt":123, "status":"idle"}
        registry = self.home / ".claude/sessions" / (str(os.getpid()) + ".json")
        channel.save(registry, {**row, "entrypoint":"claude-desktop"})
        with patch.object(channel, "running_sessions", return_value=[row]):
            for entrypoint in ("claude-desktop", "claude-desktop-3p", "local-agent", "local_agent", "remote_desktop", "cli", "claude-vscode", "sdk-ts", "", "future-client"):
                with self.subTest(entrypoint=entrypoint):
                    channel.save(registry, {**row, "entrypoint":entrypoint})
                    self.assertEqual(channel.discover(request)[0]["claude_desktop"], entrypoint in ("claude-desktop", "claude-desktop-3p", "local-agent", "local_agent", "remote_desktop"))
            for invalid in ({**row, "startedAt":122}, {**row, "sessionId":str(uuid.uuid4())}, {**row, "pid":1}):
                channel.save(registry, {**invalid, "entrypoint":"claude-desktop"})
                self.assertFalse(channel.discover(request)[0]["claude_desktop"], "stale registration claimed Desktop ownership")
            registry.write_text("invalid json")
            self.assertFalse(channel.discover(request)[0]["claude_desktop"])
            registry.unlink()
            self.assertFalse(channel.discover(request)[0]["claude_desktop"], "transcript origin was used as live ownership")
            row["entrypoint"] = "claude-desktop"
            channel.save(registry, row)  # the CLI rewrites its registration
            self.assertTrue(channel.discover(request)[0]["claude_desktop"], "explicit CLI source was ignored")
            registry.unlink()
        with patch.object(channel, "running_sessions", return_value=[]):
            self.assertFalse(channel.discover(request)[0]["claude_desktop"])

    def test_discovery_running_flag_follows_process_and_registrations(self):
        self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        registrations = self.home / ".claude/sessions"
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        rows = [{"sessionId": self.session, "pid": child.pid, "status": "idle"}]
        listing = patch.object(channel, "running_sessions", side_effect=lambda config="": [dict(row) for row in rows])
        calls = listing.start()
        self.addCleanup(listing.stop)
        channel.save(registrations / (str(child.pid) + ".json"), rows[0])
        self.assertTrue(channel.discover(request)[0]["running"])
        self.assertTrue(channel.discover(request)[0]["running"])
        self.assertEqual(calls.call_count, 1)
        # A process that dies without removing its registration is not running
        # on the very next poll: liveness is checked on every call.
        child.kill(); child.wait()
        self.assertFalse(channel.discover(request)[0]["running"])
        self.assertEqual(calls.call_count, 1)
        # A new registration reruns the listing on the next poll.
        other = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (other.kill(), other.wait()))
        rows[:] = [{"sessionId": self.session, "pid": other.pid, "status": "idle"}]
        channel.save(registrations / (str(other.pid) + ".json"), rows[0])
        self.assertTrue(channel.discover(request)[0]["running"])
        self.assertEqual(calls.call_count, 2)
        # The listing is also refreshed after AGENTS_REFRESH seconds.
        with patch.object(channel.time, "time", return_value=time.time() + channel.AGENTS_REFRESH + 1):
            channel.discover(request)
        self.assertEqual(calls.call_count, 3)

    def test_discovery_fresh_request_bypasses_guest_listing_cache(self):
        # A forced refresh from the workbench ("fresh") must rerun the process
        # listing even when the guest's cached listing is still valid.
        self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        rows = [{"sessionId": self.session, "pid": child.pid, "status": "idle"}]
        listing = patch.object(channel, "running_sessions", side_effect=lambda config="": [dict(row) for row in rows])
        calls = listing.start()
        self.addCleanup(listing.stop)
        channel.save(self.home / ".claude/sessions" / (str(child.pid) + ".json"), rows[0])
        channel.discover(request)
        channel.discover(request)
        self.assertEqual(calls.call_count, 1)
        self.assertTrue(channel.discover({**request, "fresh": True})[0]["running"])
        self.assertEqual(calls.call_count, 2)
        channel.running_sessions_cached(str(self.home / ".claude"), fresh=True)
        self.assertEqual(calls.call_count, 3)
        # Without fresh the refreshed cache is used again.
        channel.discover(request)
        self.assertEqual(calls.call_count, 3)

    def test_view_token_changes_with_every_view_input(self):
        config = self.home / ".claude"
        path = self.history(self.session, self.project, [{"type":"user", "message":{"content":"hello"}}])
        child = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(60)"])
        self.addCleanup(lambda: (child.kill(), child.wait()))
        connection = str(uuid.uuid4())
        with channel.state_file(connection) as state:
            state.update(cli_id=self.session, config=str(config), workspace=self.project, pid=child.pid)
        token, running = channel.view_token(config, self.session)
        self.assertTrue(running)
        self.assertEqual(channel.view_token(config, self.session), (token, True), "token is not stable")
        tokens = {token}
        def changed(step):
            current, _ = channel.view_token(config, self.session)
            self.assertNotIn(current, tokens, step + " kept the previous token")
            tokens.add(current)
        with path.open("a") as stream:
            stream.write(json.dumps({"type":"assistant", "uuid":str(uuid.uuid4()), "message":{"content":"reply"}}) + "\n")
        changed("an appended transcript")
        info = path.stat()
        time.sleep(0.05)  # change times advance at the kernel clock tick
        rewritten = path.read_text().replace("reply", "REPLY")
        path.write_text(rewritten)
        os.utime(path, ns=(info.st_atime_ns, info.st_mtime_ns))
        changed("an in-place rewrite with the same size and time")
        with channel.state_file(connection) as state:
            state["busy"] = True
        changed("a connection state change")
        child.kill(); child.wait()
        changed("a process exit")
        self.assertFalse(channel.view_token(config, self.session)[1])
        other = str(uuid.uuid4())
        with channel.state_file(other) as state:
            state.update(cli_id=self.session, config=str(config), workspace=self.project)
        changed("another connection for the session")
        path.unlink()
        changed("a removed transcript")

    def test_discovery_summary_cache_follows_transcript_changes(self):
        path = self.history(self.session, self.project, [{"type":"user", "message":{"content":"first title"}}])
        request = {"accounts":["default"], "workspaces":{self.project:self.project}}
        with patch.object(channel, "running_sessions", return_value=[]):
            with patch.object(channel, "history_summary", wraps=channel.history_summary) as summary:
                self.assertEqual(channel.discover(request)[0]["title"], "first title")
                self.assertEqual(channel.discover(request)[0]["title"], "first title")
                self.assertEqual(summary.call_count, 1, "unchanged transcript was reread")
                with path.open("a") as stream:
                    stream.write(json.dumps({"type":"custom-title", "customTitle":"renamed", "uuid":str(uuid.uuid4())}) + "\n")
                self.assertEqual(channel.discover(request)[0]["title"], "renamed")
                self.assertEqual(summary.call_count, 2)
                path.unlink()
                self.assertEqual(channel.discover(request), [])
        cached = channel.read_json(channel.cache_path("summaries", str(self.home / ".claude")))
        self.assertEqual(cached, {}, "removed transcript kept a cache entry")
        self.assertTrue(str(channel.cache_path("agents", "x")).startswith(str(self.home)))

    def test_purge_removes_only_target_transcripts_and_retries(self):
        target = self.history(self.session, self.project, [{"type":"user", "message":{"content":"delete this"}}])
        other = self.history(str(uuid.uuid4()), self.project, [{"type":"user", "message":{"content":"keep this"}}])
        child = target.parent / self.session / "subagents" / "agent-fixture.jsonl"
        child.parent.mkdir(parents=True)
        child.write_text("child history")
        project_file = self.home / "project" / "main.py"
        project_file.parent.mkdir()
        project_file.write_text("project content")
        request = {"cli_id":self.session, "account":"default", "workspace":self.project, "expect_history":True}
        with patch.object(channel, "active_session", return_value=True):
            with self.assertRaises(ValueError): channel.purge_session(request)
        self.assertTrue(target.exists())
        with patch.object(channel, "active_session", return_value=False):
            with self.assertRaises(ValueError): channel.purge_session({**request, "workspace":self.project + "-other"})
            self.assertTrue(channel.purge_session(request)["ok"])
            self.assertTrue(channel.purge_session(request)["ok"])
        self.assertFalse(target.exists())
        self.assertFalse(child.parent.parent.exists())
        self.assertTrue(other.exists())
        self.assertEqual(project_file.read_text(), "project content")

    def test_only_cage_default_policy_is_migrated(self):
        policy = self.home / "managed-settings.json"
        original = {"permissions": {"defaultMode": "bypassPermissions"}, "tui": "fullscreen"}
        policy.write_text(json.dumps(original))
        def path(value):
            return policy if str(value) == "/etc/claude-code/managed-settings.json" else Path(value)
        def migrate(args, **kwargs):
            code = args[-1].replace("/etc/claude-code/managed-settings.json", str(policy))
            exec(code, {"__name__": "migration_test"})
        with patch.object(channel, "Path", path), patch.object(channel.sys, "platform", "linux"), patch.object(channel.subprocess, "run", side_effect=migrate) as run:
            self.assertTrue(channel.migrate_cage_policy())
            self.assertTrue(json.loads(policy.read_text())["channelsEnabled"])
            backup = policy.with_name("managed-settings.json.before-channels")
            self.assertEqual(json.loads(backup.read_text()), original)
            blocked = {**original, "channelsEnabled": False}
            policy.write_text(json.dumps(blocked))
            channel.migrate_cage_policy()
            self.assertEqual(json.loads(policy.read_text()), blocked)
            self.assertEqual(run.call_count, 1)

    @patch.object(channel, "running_sessions", return_value=[])
    def test_history_projects_and_channel_identity(self, _registry):
        request = str(uuid.uuid4())
        self.history(self.session, self.project + "/nested", [
            {"type": "user", "message": {"content": "desktop question"}},
            {"type": "assistant", "message": {"content": [{"type": "text", "text": "desktop answer"}]}},
            {"type": "assistant", "message": {"model":"<synthetic>", "content": [{"type": "text", "text": "No response requested."}]}},
            {"type": "user", "isMeta": True, "message": {"content": "system metadata"}},
            {"type": "user", "isMeta": True, "message": {"content": '<channel source="cage" cage_request="' + request + '">\nphone question\n</channel>'}},
            {"type": "user", "message": {"content": [{"type": "tool_result", "content": "private tool output"}]}},
            {"type": "assistant", "message": {"content": [{"type": "text", "text": "phone answer"}]}},
        ])
        self.history(str(uuid.uuid4()), self.project + "-other", [{"type": "user", "message": {"content": "outside project"}}])
        found = channel.discover({"accounts": ["default"], "workspaces": [self.project]})
        self.assertEqual([item["cli_id"] for item in found], [self.session])
        view = channel.view(channel.config_directory("default"), self.session)
        self.assertFalse(view["can_send"])
        self.assertEqual(len(view["turns"]), 2)
        self.assertEqual(view["turns"][1]["id"], request)
        self.assertEqual(view["turns"][1]["prompt"], "phone question")
        self.assertEqual(view["turns"][1]["text"], "phone answer")
        self.assertNotIn("private tool output", json.dumps(view))

    def test_history_pairs_tool_only_rows_and_keeps_task_notice(self):
        self.history(self.session, self.project, [
            {"type": "user", "message": {"content": "run"}},
            {"type": "assistant", "message": {"content": [
                {"type": "tool_use", "id": "tool-1", "name": "Bash", "input": {"description": "检查结果", "command": "private-command"}},
                {"type": "tool_use", "id": "tool-2", "name": "Read", "input": {"file_path": "result.md"}},
            ]}},
            {"type": "user", "message": {"content": [
                {"type": "tool_result", "tool_use_id": "tool-2", "content": "private-output"},
                {"type": "tool_result", "tool_use_id": "tool-1", "is_error": True},
            ]}},
            {"type": "user", "isMeta": True, "message": {"content": "<task-notification><summary>完成</summary></task-notification>"}},
        ])
        view = channel.view(channel.config_directory("default"), self.session)
        self.assertEqual(len(view["turns"]), 2)
        tools = view["turns"][0]["tools"]
        self.assertEqual([(t["name"], t["status"], t["detail"]) for t in tools],
                         [("Bash", "failed", "检查结果"), ("Read", "completed", "result.md")])
        self.assertTrue(view["turns"][1]["prompt"].startswith("<task-notification>"))
        self.assertNotIn("private-", json.dumps(view))

    def test_concurrent_send_and_stale_approval(self):
        with channel.state_file(self.session) as state:
            state.update(cli_id=self.session, config=str(channel.config_directory("default")), workspace=self.project, pid=os.getpid())
        process = subprocess.Popen([sys.executable, "-I", str(source), "serve", self.session],
                                   env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        def stop():
            process.stdin.close()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
            process.stdout.close()
            process.stderr.close()
        self.addCleanup(stop)
        def event(message):
            process.stdin.write(json.dumps({"jsonrpc": "2.0", **message}) + "\n")
            process.stdin.flush()
        event({"id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05"}})
        handshake = json.loads(process.stdout.readline())["result"]
        self.assertIn("claude/channel/permission", handshake["capabilities"]["experimental"])
        self.assertNotIn("cage", json.dumps(handshake).lower())
        self.assertNotIn("guest", json.dumps(handshake).lower())
        event({"method": "notifications/initialized"})
        def rpc(**fields):
            result = subprocess.run([sys.executable, "-I", str(source), "rpc", "-"], env=self.env, text=True,
                                    input=json.dumps({"cli_id": self.session, "connection": self.session, **fields}), capture_output=True, check=True)
            return json.loads(result.stdout)
        request = str(uuid.uuid4())
        with concurrent.futures.ThreadPoolExecutor(2) as workers:
            replies = list(workers.map(lambda _: rpc(action="send", request_id=request, text="once"), range(2)))
        self.assertEqual(replies, [{"ok": True}, {"ok": True}])
        sent = json.loads(process.stdout.readline())
        self.assertEqual(sent["params"]["meta"]["request_id"], request)
        self.assertFalse(select.select([process.stdout], [], [], 0.1)[0])
        self.assertIn("error", rpc(action="send", request_id=request, text="changed"))
        event({"method": "notifications/claude/channel/permission_request", "params": {
            "request_id": "abcde", "tool_name": "Bash", "input_preview": '{"command":"echo test"}'}})
        path = self.root / self.session / "state.json"
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline and not channel.read_json(path).get("approvals"):
            time.sleep(0.01)
        approval = channel.read_json(path)["approvals"][0]
        self.assertIn("error", rpc(action="approve", approval_id=str(uuid.uuid4()), allow=True))
        self.assertEqual(rpc(action="approve", approval_id=approval["id"], allow=False), {"ok": True})
        self.assertEqual(json.loads(process.stdout.readline())["params"], {"request_id": "abcde", "behavior": "deny"})
        self.assertIn("error", rpc(action="approve", approval_id=approval["id"], allow=True))
        with channel.state_file(self.session) as state:
            state["resume_task"] = True
        self.assertEqual(rpc(action="resume"), {"ok":True})
        self.assertEqual(rpc(action="resume"), {"ok":True})
        resumed = json.loads(process.stdout.readline())
        self.assertEqual(resumed["params"]["meta"], {"resume":"true"})
        self.assertFalse(select.select([process.stdout], [], [], 0.1)[0], "resume was injected twice")

    def test_launch_preserves_status_line_padding_and_utf8_state(self):
        utf8_path = self.root / "utf8.json"
        channel.save(utf8_path, {"title": "中文会话🚀"})
        self.assertEqual(channel.read_json(utf8_path)["title"], "中文会话🚀")
        fake_account = self.home / "cage-claude-account"
        fake_account.write_text(
            "def profile(name): return name\n"
            "def has_status_line(base): return False\n"
            "def status_line(command): return {'type': 'command', 'command': command, 'padding': 2}\n",
            encoding="utf-8",
        )
        connection = str(uuid.uuid4())
        account_id = "1" * 24
        with patch.object(channel, "migrate_cage_policy"), patch.object(channel, "active_session", return_value=False), \
                patch.object(channel.os, "execvpe") as execute:
            channel.launch({"id": connection, "session_id": self.session,
                            "prefix": ["env", "CAGE_CLAUDE_SUBJECT=" + "a" * 64, str(fake_account), "run", account_id]})
        self.assertTrue(execute.called)
        settings = channel.read_json(self.root / connection / "settings.json")
        self.assertEqual(settings["statusLine"]["padding"], 2)

    def test_turn_completion_state_deduplicates_and_suppresses_failures(self):
        connection = str(uuid.uuid4())
        state_path = self.root / connection / "state.json"
        def fire(event_name, **extra):
            payload = {"hook_event_name": event_name, "session_id": self.session, "cwd": self.project, **extra}
            with patch.object(channel.sys, "stdin", io.StringIO(json.dumps(payload))):
                channel.hook(connection)

        # Stray Stop before any prompt does not advance turn_done.
        fire("Stop")
        self.assertIsNone(channel.read_json(state_path).get("turn_done"))

        # Turn 1 completes normally; duplicate Stop keeps turn_done at 1.
        fire("UserPromptSubmit")
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)

        # Turn 2 ends with StopFailure; subsequent Stop must not advance turn_done.
        fire("UserPromptSubmit")
        fire("StopFailure", error="rate_limit")
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)

        # Turn 3 canceled via stopped flag; Stop must not advance turn_done.
        fire("UserPromptSubmit")
        with channel.state_file(connection) as state:
            state["stopped"] = True
            state["busy"] = False
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)

        # Turn 4 ends via SessionEnd; no completion advance.
        fire("UserPromptSubmit")
        fire("SessionEnd")
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 1)

        # Turn 5 completes normally (continuous second completed turn).
        fire("UserPromptSubmit")
        fire("Stop")
        self.assertEqual(channel.read_json(state_path).get("turn_done"), 2)

    def test_late_stop_does_not_release_a_newer_send(self):
        connection = str(uuid.uuid4())
        state_path = self.root / connection / "state.json"
        transcript = self.home / "transcript.jsonl"
        transcript.write_text(json.dumps({"type": "user", "message": {"content": "earlier"}}) + "\n")
        def fire(event_name):
            payload = {"hook_event_name": event_name, "session_id": self.session, "cwd": self.project, "transcript_path": str(transcript)}
            with patch.object(channel.sys, "stdin", io.StringIO(json.dumps(payload))):
                channel.hook(connection)

        fire("UserPromptSubmit")
        # The phone stops the turn, then a new send is admitted before the
        # cancelled turn's Stop hook arrives.
        with channel.state_file(connection) as state:
            state.update(stopped=True, busy=False)
        request_id = str(uuid.uuid4())
        with channel.state_file(connection) as state:
            state.pop("stopped", None)
            state["pending_send"] = request_id
        fire("Stop")
        state = channel.read_json(state_path)
        self.assertEqual(state.get("pending_send"), request_id, "late Stop released the newer send")
        self.assertIsNone(state.get("turn_done"), "late Stop counted as a completed reply")
        # Once Claude has taken the message, its own Stop completes the turn.
        with transcript.open("a") as stream:
            stream.write(json.dumps({"type": "user", "isMeta": True, "message": {"content": f'<channel source="cage" request_id="{request_id}">\nhi\n</channel>'}}) + "\n")
        fire("Stop")
        state = channel.read_json(state_path)
        self.assertIsNone(state.get("pending_send"))
        self.assertEqual(state.get("turn_done"), 1)
        # A missing transcript never releases a send.
        with channel.state_file(connection) as state:
            state["pending_send"] = str(uuid.uuid4())
        transcript.unlink()
        fire("Stop")
        self.assertIsNotNone(channel.read_json(state_path).get("pending_send"))

    def watcher(self, request):
        source = Path(__file__).with_name("cli_events_watch.py")
        helper = Path(__file__).with_name("cli_channel.py").read_text(encoding="utf-8")
        # Mirror the host: the watcher reuses cli_channel.py's ROOT line.
        root = next(line for line in helper.split("\n") if line.startswith("ROOT = "))
        script = self.home / "watch.py"
        script.write_text("import os\nfrom pathlib import Path\n_controller_context = dict(os.environ)\n" + root + "\n" + source.read_text(encoding="utf-8"))
        watcher = subprocess.Popen(
            [sys.executable, "-I", str(script), json.dumps(request)],
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=self.env,
        )
        self.addCleanup(lambda: (watcher.kill(), watcher.wait(timeout=5), watcher.stdout.close(), watcher.stderr.close()))
        return watcher

    def read_event(self, watcher, timeout=5):
        ready = select.select([watcher.stdout], [], [], timeout)[0]
        self.assertTrue(ready, "watcher produced no event")
        return json.loads(watcher.stdout.readline())

    def test_watch_streams_fresh_events_for_active_connections(self):
        for inotify in (True, False):
            with self.subTest(inotify=inotify):
                stale, active, old, late = (str(uuid.uuid4()) for _ in range(4))
                now = time.time()
                channel.save(self.root / stale / "state.json", {"cli_id": self.session, "turn_done": 3, "updated_at": now})
                channel.save(self.root / active / "state.json", {"cli_id": self.session, "turn_done": 1, "updated_at": now})
                # A completion from before the stream started is a backlog.
                channel.save(self.root / old / "state.json", {"cli_id": self.session, "turn_done": 4, "updated_at": now - 600,
                                                             "approvals": [{"id": "a-old"}]})
                watcher = self.watcher({"connections": [active, old, late], "heartbeat": 30, "inotify": inotify})
                first = self.read_event(watcher)
                self.assertEqual(first["id"], f"{active}:turn:1")
                self.assertEqual(first["event"], "turn_completed")
                channel.save(self.root / active / "state.json", {"cli_id": self.session, "turn_done": 2, "updated_at": time.time()})
                self.assertEqual(self.read_event(watcher)["id"], f"{active}:turn:2")
                # Inactive connections are never read.
                channel.save(self.root / stale / "state.json", {"cli_id": self.session, "turn_done": 4, "updated_at": time.time()})
                channel.save(self.root / old / "state.json", {"cli_id": self.session, "turn_done": 5, "updated_at": time.time()})
                self.assertEqual(self.read_event(watcher)["id"], f"{old}:turn:5")
                # A connection whose directory appears after the watcher started.
                channel.save(self.root / late / "state.json", {"cli_id": self.session, "approvals": [{"id": "a1"}], "updated_at": time.time()})
                event = self.read_event(watcher)
                self.assertEqual((event["id"], event["event"]), (f"{late}:approval:a1", "approval_requested"))
                self.assertFalse(select.select([watcher.stdout], [], [], 0.3)[0], "unexpected extra event")

if __name__ == "__main__":
    unittest.main()
