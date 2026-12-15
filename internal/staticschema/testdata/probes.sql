-- One statement per line. Disposable transaction only. Empty inert path columns.
-- Minimal rows exercise the defaults (no simulated login, key, or files).
INSERT INTO apps(domain,app_path) VALUES('first.example.test','');
SELECT id,domain,app_type,source,branch,port,webserver,ssl_enabled,status,is_static,env_vars,layout,keep_releases,persistent_paths,memory_max_mb,cpu_quota_percent,tasks_max,health_path,health_expect,health_timeout,zero_downtime,active_color,drain_seconds,created_at=strftime('%Y-%m-%d %H:%M:%S',created_at),updated_at=created_at,deployed_at,compose_project,site_name,follow_tags,backup_before_update,identity,project_id,environment_id FROM apps;
INSERT INTO sites(app_id,domain,config_path) VALUES(1,'first.example.test','');
SELECT id,app_id,domain,webserver,enabled,is_static,document_root,proxy_port,ssl_enabled,created_at=strftime('%Y-%m-%d %H:%M:%S',created_at),created_at=updated_at,project_id,environment_id FROM sites;
INSERT INTO domains(app_id,domain,kind) VALUES(1,'first.example.test','primary');
SELECT * FROM domains;
INSERT INTO releases(app_id,id,created_at,status,path) VALUES(1,'r1','t0','built','');
SELECT id,app_id,git_commit,created_at,activated_at,status FROM releases;
INSERT INTO deployments(domain,status,triggered_by,started_at) VALUES('first.example.test','queued','panel','t1');
SELECT id,domain,status,triggered_by,git_commit,git_branch,started_at,finished_at,duration_s,error,job_id,release_id,commit_message,snapshot_backup,schema_changed,hooks,warnings,cancelled_at,cancelled_by,certificate_state,certificate_output FROM deployments;

-- Establish two genuine project/environment pairs and reject mismatches on both writes.
INSERT INTO projects(team_id,slug,name,created_at) VALUES(1,'second','Second',1);
INSERT INTO environments(project_id,slug,name,created_at) VALUES(2,'production','Production',1);
UPDATE apps SET project_id=1,environment_id=1,is_static=1,app_type='static' WHERE id=1;
UPDATE sites SET project_id=1,environment_id=1,is_static=1 WHERE id=1;
INSERT INTO apps(domain,app_path,project_id,environment_id) VALUES('mismatch.example.test','',1,2);
INSERT INTO sites(domain,config_path,project_id,environment_id) VALUES('mismatch.example.test','',2,1);
INSERT INTO apps(domain,app_path,environment_id) VALUES('no-project.example.test','',1);
INSERT INTO sites(domain,config_path,environment_id) VALUES('no-project.example.test','',1);
UPDATE apps SET project_id=2 WHERE id=1;
UPDATE sites SET environment_id=2 WHERE id=1;
INSERT INTO apps(domain,app_path,project_id) VALUES('missing.example.test','',99);
INSERT INTO sites(app_id,domain,config_path) VALUES(99,'missing.example.test','');
DELETE FROM environments WHERE id=1;
DELETE FROM projects WHERE id=1;
INSERT INTO apps(domain,app_path,project_id,environment_id) VALUES('second.example.test','',2,2);
INSERT INTO sites(app_id,domain,config_path,project_id,environment_id) VALUES(2,'second.example.test','',2,2);
INSERT INTO apps(domain,app_path) VALUES('first.example.test','');
INSERT INTO sites(app_id,domain,config_path) VALUES(2,'first.example.test','');
INSERT INTO apps(domain) VALUES('bad.example.test');
INSERT INTO sites(domain) VALUES('bad.example.test');
SELECT id,project_id,environment_id FROM apps ORDER BY id;
SELECT id,app_id,project_id,environment_id FROM sites ORDER BY id;

-- A partial unique index limits primaries per app, not aliases or redirects.
INSERT INTO domains(app_id,domain,kind) VALUES(1,'alias.example.test','alias'),(1,'other.example.test','alias'),(1,'redirect.example.test','redirect');
INSERT INTO domains(app_id,domain,kind) VALUES(2,'second.example.test','primary');
INSERT INTO domains(app_id,domain,kind) VALUES(1,'extra.example.test','primary');
INSERT INTO domains(app_id,domain,kind) VALUES(2,'alias.example.test','redirect');
INSERT INTO domains(app_id,domain,kind) VALUES(2,'wrong.example.test','unsupported');
INSERT INTO domains(app_id,domain,kind) VALUES(99,'orphan.example.test','alias');
UPDATE domains SET kind='primary' WHERE domain='alias.example.test';
SELECT id,app_id,domain,kind,enabled,certificate FROM domains ORDER BY id;

-- Release IDs are app-scoped. Deployment history has no app, release or job FK.
INSERT INTO releases(app_id,id,created_at,status,path) VALUES(1,'r1','t1','active','');
INSERT INTO releases(app_id,id,created_at,status,path) VALUES(2,'r1','t1','active','');
INSERT INTO releases(app_id,id,created_at,status,path) VALUES(1,'r2','t2','superseded',''),(1,'r3','t3','failed',''),(1,'r4','t4','rolled_back','');
INSERT INTO releases(app_id,id,created_at,status,path) VALUES(1,'r5','t5','queued','');
INSERT INTO releases(app_id,id,created_at,status,path) VALUES(99,'r5','t5','built','');
INSERT INTO deployments(domain,status,triggered_by,started_at) VALUES('first.example.test','active','cli','t1');
INSERT INTO deployments(domain,status,triggered_by,started_at) VALUES('first.example.test','success','unknown','t1');
INSERT INTO deployments(domain,status,triggered_by,started_at,job_id,release_id) VALUES('first.example.test','running','cli','t2','j1','r1'),('first.example.test','success','webhook','t3','j2','r1'),('first.example.test','failed','panel','t4','j3','r2'),('first.example.test','rolled_back','cli','t5','j4','r3');
SELECT app_id,id,status FROM releases ORDER BY app_id,created_at DESC;
DELETE FROM apps WHERE id=1;
SELECT id,domain FROM sites ORDER BY id;
SELECT app_id,domain FROM domains ORDER BY id;
SELECT app_id,id,status FROM releases ORDER BY app_id,created_at DESC;
SELECT domain,status,triggered_by,job_id,release_id FROM deployments ORDER BY domain,started_at DESC;
DELETE FROM environments WHERE id=1;
DELETE FROM projects WHERE id=1;
SELECT id,project_id,environment_id FROM apps ORDER BY id;
