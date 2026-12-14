"""Run with python3 -m unittest discover -s tools/miniapp/preview."""
import unittest
from server import dispatch, session


class PreviewTest(unittest.TestCase):
    def setUp(self):
        session.cache_clear()
        self.headers = {'X-Watcher-Web-Session': 'demo'}
        self.state = session('one', 'booking')

    def request(self, action, **data):
        return dispatch(self.headers, action, data, '', 'booking', 'pl', self.state)

    def test_commands(self):
        pause = dict(ID=1, ConfigVersion=1, Status='paused')
        self.assertEqual(self.request('status', **pause)[0], 200)
        self.assertEqual(self.request('status', **pause)[0], 412)
        self.assertEqual(self.request('load')[1]['Watches'][0]['Status'], 'paused')
        self.assertEqual(self.request('schedule')[1]['ConfigVersion'], 2)
        self.assertEqual(session('two', 'booking')['watches'][1]['Status'], 'active')
        self.assertEqual(self.request('unknown')[0], 404)

    def test_viewer_and_preferences(self):
        self.assertEqual(len(self.request('connect')[1]['ticket']), 64)
        self.headers = {'Host': 'localhost'}
        self.assertIn('ticket', self.request('resume-viewer')[1])
        self.request('settings', Locale='uk', CityID=0, Ratings={'Enabled': True})
        snapshot = self.request('load')[1]
        self.assertEqual(snapshot['Locale'], 'uk')
        self.assertTrue(snapshot['Ratings']['Enabled'])
        self.assertEqual(snapshot['CityID'], 0)
