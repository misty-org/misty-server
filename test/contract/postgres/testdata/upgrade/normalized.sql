-- Omit randomized identifiers and ciphertext for comparison with an
-- independently seeded fresh install. Existing default channels may differ.
SELECT set_config('app.rls_mode','service',false);
SELECT 'audience',s.name,c.audience,c.kind,c.title,u.email,misty_can_read_space_conversation(c.id,u.id)
 FROM space_conversations c JOIN spaces s ON s.id=c.space_id CROSS JOIN users u
 WHERE NOT c.is_orchestrator ORDER BY 2,3,4,5,6;
SELECT 'membership',s.name,u.email,sm.role,sm.portrait_slot FROM space_members sm JOIN spaces s ON s.id=sm.space_id JOIN users u ON u.id=sm.user_id ORDER BY 2,3;
SELECT 'private',u.email,count(d.id) FROM users u LEFT JOIN security_domains d ON d.kind='personal' AND d.owner_user_id=u.id GROUP BY u.email ORDER BY 2;
SELECT 'devices',u.email,d.device_id,d.platform,d.remote_control FROM account_devices d JOIN users u ON u.id=d.user_id ORDER BY 2,3;
SELECT 'turns',kind,client_nonce,COALESCE(space_result_only,false) FROM space_agent_messages ORDER BY 2,3;
SELECT 'queue',client_nonce,target_device_id FROM space_agent_queue ORDER BY 2,3;
SELECT 'versions',s.name,a.name,v.version,v.sha256 FROM space_artifacts a JOIN space_artifact_versions v ON v.artifact_id=a.id JOIN spaces s ON s.id=a.space_id ORDER BY 2,3,4;
