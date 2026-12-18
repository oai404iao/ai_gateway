CREATE TEMP TABLE fixture AS SELECT ag_md5_uuid('user') AS uid, ag_md5_uuid('group') AS grp,
    ag_md5_uuid('channel') AS ch, ag_md5_uuid('model') AS model, ag_md5_uuid('profile') AS profile;
CREATE TEMP TABLE operations AS SELECT op, ag_md5_uuid('capability-'||op) AS capability,
    ag_md5_uuid('rule-'||op) AS rule, ag_md5_uuid('tier-'||op) AS tier
    FROM (SELECT 'chat_completion' AS op UNION ALL SELECT 'responses');
INSERT INTO users(id,email,display_name,role,status,balance_amount)
    SELECT uid,'parity@example.test','Parity','user','active','10' FROM fixture;
INSERT INTO models(id,source_model_id,display_name,provider_name,enabled,currency,
    price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at)
    SELECT model,'parity-model','Parity Model','test',1,'USD',1000,'1','0.5','1','2',ag_now() FROM fixture;
INSERT INTO routing_groups(id,name,enabled) SELECT grp,'parity',1 FROM fixture;
INSERT INTO group_identity_registry(id,label,created_at,canonical_group_id) SELECT grp,'parity',ag_now(),grp FROM fixture;
INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls)
    SELECT ch,'parity','bearer','local-mock-only',json_array(:mock) FROM fixture;
INSERT INTO upstream_accesses(id,name,connector_kind,base_url,enabled) SELECT ch,'parity','general',:mock,1 FROM fixture;
INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) SELECT ch,grp,ch,ch,'parity',1 FROM fixture;
INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions,allowed_group_ids)
    SELECT ag_md5_uuid('key'),uid,'parity','local-parity-only','active',json_array('proxy','models.read'),json_array(grp) FROM fixture;
INSERT INTO model_routing_profiles(id,model_id) SELECT profile,model FROM fixture;
INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models)
    SELECT capability,ch,op,1,json_array('upstream-alias') FROM fixture,operations;
INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id)
    SELECT capability,op,ag_now(),ch,capability FROM fixture,operations;
INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled) SELECT rule,profile,op,1 FROM fixture,operations;
INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id) SELECT rule,op,ag_now(),rule FROM operations;
INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) SELECT tier,rule,op,0,'weighted_random' FROM operations;
INSERT INTO model_capability_candidates(tier_id,operation,capability_id,upstream_model,weight)
    SELECT tier,op,capability,'upstream-alias',1 FROM operations;
