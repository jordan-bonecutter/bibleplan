import { render, screen } from '@testing-library/react';
import App from './App';

test('shows the plan and previews the reading for the start date', async () => {
  global.fetch = jest.fn(() => Promise.resolve({
    ok: true,
    json: () => Promise.resolve(['Genesis 9,10', 'Matthew 9', 'Ezra 9', 'Acts 9']),
  }));

  render(<App />);

  expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent(/Bible Reading Plan/);
  expect(screen.getByRole('button', { name: /send me the readings/i })).toBeInTheDocument();
  expect(await screen.findByText('Genesis 9, 10')).toBeInTheDocument();
  expect(screen.getByText('Acts 9')).toBeInTheDocument();
});
