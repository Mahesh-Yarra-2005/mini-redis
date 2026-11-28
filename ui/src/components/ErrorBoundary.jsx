import { Component } from 'react'

export default class ErrorBoundary extends Component {
  constructor(props) {
    super(props)
    this.state = { hasError: false, message: '' }
  }

  static getDerivedStateFromError(error) {
    return {
      hasError: true,
      message: error?.message || 'An unexpected rendering error occurred.',
    }
  }

  render() {
    if (this.state.hasError) {
      return (
        <div className="page">
          <div className="panel" role="alert">
            <h2>Something went wrong</h2>
            <p className="muted" style={{ marginBottom: '1rem' }}>
              {this.state.message}
            </p>
            <button
              type="button"
              className="btn btn-primary"
              onClick={() => window.location.reload()}
            >
              Reload Playground
            </button>
          </div>
        </div>
      )
    }
    return this.props.children
  }
}
