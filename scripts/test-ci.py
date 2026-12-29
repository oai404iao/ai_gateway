import unittest
from pathlib import Path

import yaml

from ci_gate import REQUIRED, evaluate
from local_checks import selection


class GateTests(unittest.TestCase):
    def setUp(self):
        self.jobs = {name: {'result': 'success'} for name in REQUIRED}
        self.jobs['changes']['outputs'] = {'deps': 'true'}
        self.review = self.jobs['dependency-review']

    def test_direct_dependencies(self):
        jobs = yaml.load(Path('.github/workflows/ci.yml').read_text(), Loader=yaml.BaseLoader)['jobs']
        self.assertEqual(set(jobs) - {'ci-gate'}, REQUIRED)
        self.assertEqual(set(jobs['ci-gate']['needs']), REQUIRED)
        self.assertEqual(jobs['dependency-review']['needs'], 'changes')
        for name in REQUIRED - {'dependency-review'}:
            self.assertNotIn('needs', jobs[name])

    def test_missing_or_unsuccessful(self):
        self.assertTrue(evaluate('pull_request', self.jobs))
        for result in ('cancelled', 'failure', 'skipped', ''):
            self.jobs['go-race']['result'] = result
            self.assertFalse(evaluate('pull_request', self.jobs))
        del self.jobs['go-race']
        self.assertFalse(evaluate('pull_request', self.jobs))

    def test_review_skip_requires_evidence(self):
        self.review['result'] = 'skipped'
        self.assertTrue(evaluate('push', self.jobs))
        self.assertFalse(evaluate('pull_request', self.jobs))
        self.jobs['changes']['outputs'] = {}
        self.assertFalse(evaluate('pull_request', self.jobs))
        self.jobs['changes']['outputs']['deps'] = 'false'
        self.assertTrue(evaluate('pull_request', self.jobs))
        self.jobs['changes']['result'] = 'failure'
        self.assertFalse(evaluate('pull_request', self.jobs))
        self.assertFalse(evaluate('push', self.jobs))


class FeedbackTests(unittest.TestCase):
    def test_transport_includes_unfiltered_go_package(self):
        targets, _, _, packages = selection(['internal/transport/retire_test.go'])
        self.assertIn('./internal/transport', packages)
        self.assertIn('verify-transport', targets)

    def test_postgres_tests_need_disposable_databases(self):
        self.assertIsNone(selection(['internal/relay/config_timeouts_linux_test.go']))
        self.assertIsNone(selection(['internal/quota/quota_test.go']))

    def test_production_boundaries(self):
        for path in ('internal/routing/write.go', 'internal/routing/session.go', 'internal/billing/billing.go',
                     'internal/upstream/usage.go', 'internal/policy/request.go'):
            with self.subTest(path=path):
                self.assertIsNone(selection([path]))
        self.assertIn('./internal/transform', selection(['internal/transform/plan.go'])[3])
        self.assertIn('./internal/routing', selection(['internal/routing/header_test.go'])[3])
        self.assertIn('./internal/policy', selection(['internal/policy/request_test.go'])[3])

    def test_console_gateway_boundaries(self):
        for path in ('api/session.ts', 'entities/routing.ts', 'features/sessions/api.ts',
                     'features/admin/providers/oauth/api.ts', 'app/providers.tsx'):
            with self.subTest(path=path):
                self.assertIsNone(selection(['web/console/src/' + path]))
        _, unit, _, _ = selection(['web/console/src/features/sessions/session-display.ts'])
        self.assertEqual(unit, {'src/features/sessions/session-display.test.ts'})

    def test_mixed_scope(self):
        targets, unit, specs, packages = selection([
            'README.md', 'web/console/src/api/errors.test.ts',
            'web/console/e2e/smoke.spec.ts', 'internal/transform/plan_test.go',
        ])
        self.assertEqual(targets, {'check-docs'})
        self.assertEqual(unit, {'src/api/errors.test.ts'})
        self.assertTrue(specs)
        self.assertEqual(packages, {'./internal/transform'})

    def test_widen_scope(self):
        self.assertIsNone(selection(['README.md', 'go.mod']))
        self.assertIsNone(selection(['docs/reference/request-allowlists.json']))
        self.assertIsNone(selection(['internal/removed/old_test.go']))
        self.assertIn('verify-console', selection(['web/console/src/test/msw.ts'])[0])


if __name__ == '__main__':
    unittest.main()
