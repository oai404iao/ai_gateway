BEGIN;
SELECT set_config('parity.mock', :'mock', true);
DO $$
DECLARE
    uid uuid := gen_random_uuid();
    grp uuid := gen_random_uuid();
    ch uuid := gen_random_uuid();
    model uuid := gen_random_uuid();
    profile uuid := gen_random_uuid();
    capability uuid;
    rule uuid;
    tier uuid;
    op text;
    base text := current_setting('parity.mock');
BEGIN
    INSERT INTO users(id,email,display_name,role,status,balance_amount)
        VALUES(uid,'parity@example.test','Parity','user','active',10);
    INSERT INTO models(id,source_model_id,display_name,provider_name,enabled,currency,
        price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at)
        VALUES(model,'parity-model','Parity Model','test',true,'USD',1000,1,0.5,1,2,now());
    INSERT INTO routing_groups(id,name,enabled) VALUES(grp,'parity',true);
    INSERT INTO group_identity_registry(id,label,created_at,canonical_group_id) VALUES(grp,'parity',now(),grp);
    INSERT INTO upstream_credentials(id,name,kind,secret,allowed_base_urls)
        VALUES(ch,'parity','bearer','local-mock-only',jsonb_build_array(base));
    INSERT INTO upstream_accesses(id,name,connector_kind,base_url,enabled) VALUES(ch,'parity','general',base,true);
    INSERT INTO upstream_channels(id,group_id,access_id,credential_id,name,enabled) VALUES(ch,grp,ch,ch,'parity',true);
    INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions,allowed_group_ids)
        VALUES(gen_random_uuid(),uid,'parity','local-parity-only','active',ARRAY['proxy','models.read'],ARRAY[grp]);
    INSERT INTO model_routing_profiles(id,model_id) VALUES(profile,model);
    FOREACH op IN ARRAY ARRAY['chat_completion','responses'] LOOP
        capability := gen_random_uuid();
        rule := gen_random_uuid();
        tier := gen_random_uuid();
        INSERT INTO channel_capabilities(id,channel_id,operation,enabled,available_models)
            VALUES(capability,ch,op,true,ARRAY['upstream-alias']);
        INSERT INTO channel_identity_registry(id,label,created_at,canonical_channel_id,capability_id)
            VALUES(capability,op,now(),ch,capability);
        INSERT INTO model_operation_rules(id,model_routing_profile_id,operation,enabled) VALUES(rule,profile,op,true);
        INSERT INTO model_rule_identity_registry(id,label,created_at,canonical_rule_id) VALUES(rule,op,now(),rule);
        INSERT INTO model_capability_tiers(id,rule_id,operation,priority,strategy) VALUES(tier,rule,op,0,'weighted_random');
        INSERT INTO model_capability_candidates(tier_id,operation,capability_id,upstream_model,weight)
            VALUES(tier,op,capability,'upstream-alias',1);
    END LOOP;
END $$;
COMMIT;
